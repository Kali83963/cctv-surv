package events

import (
	"encoding/json"
	"fmt"
	"math"

	"google.golang.org/protobuf/proto"

	"campusvision/internal/gen/eventsv1"
)

// Content types carried in the NATS "Content-Type" header. REQ-007-3
const (
	HeaderContentType = "Content-Type"
	ContentTypeProto  = "application/x-protobuf"
	ContentTypeJSON   = "application/json"
)

// Format selects the wire format publishers use.
type Format string

const (
	FormatProto Format = "proto"
	FormatJSON  Format = "json" // rollback / mixed-fleet fallback
)

// ParseFormat validates a format name.
func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case FormatProto, FormatJSON:
		return Format(s), nil
	}
	return "", fmt.Errorf("unknown event format %q (want proto or json)", s)
}

// ContentType is the header value for f.
func (f Format) ContentType() string {
	if f == FormatJSON {
		return ContentTypeJSON
	}
	return ContentTypeProto
}

// isProto decides by header only: anything but protobuf (including no header) is legacy JSON.
func isProto(contentType string) bool { return contentType == ContentTypeProto }

// fixed converts a value rounded to 1/scale (REQ-004-8) to its integer wire form.
func fixed(v, scale float64) int32 {
	n := math.Round(v * scale)
	return int32(max(min(n, math.MaxInt32), math.MinInt32))
}

func toPB(b DetectionBatch) *eventsv1.DetectionBatch {
	pb := &eventsv1.DetectionBatch{V: uint32(b.V), SiteId: b.SiteID, FloorId: b.FloorID, CameraId: b.CameraID,
		TsMs: b.TS, JobId: b.JobID, TenantId: b.TenantID, Detections: make([]*eventsv1.Detection, len(b.Detections))}
	for i, d := range b.Detections {
		pb.Detections[i] = &eventsv1.Detection{
			TrackId:      d.TrackID,
			BboxDpx:      []int32{fixed(d.BBox[0], 10), fixed(d.BBox[1], 10), fixed(d.BBox[2], 10), fixed(d.BBox[3], 10)},
			ConfPermille: uint32(max(fixed(d.Conf, 1000), 0)),
			FootDpx:      []int32{fixed(d.Foot[0], 10), fixed(d.Foot[1], 10)},
			WorldMm:      []int32{fixed(d.World[0], 1000), fixed(d.World[1], 1000)},
			VelMmS:       []int32{fixed(d.Vel[0], 1000), fixed(d.Vel[1], 1000)},
			Owned:        d.Owned,
		}
	}
	return pb
}

// vals reads n values from a repeated field, tolerating short slices from other producers.
func vals(xs []int32, n int, scale float64) []float64 {
	out := make([]float64, n)
	for i := 0; i < n && i < len(xs); i++ {
		out[i] = float64(xs[i]) / scale
	}
	return out
}

func fromPB(pb *eventsv1.DetectionBatch) DetectionBatch {
	b := DetectionBatch{V: int(pb.GetV()), SiteID: pb.GetSiteId(), FloorID: pb.GetFloorId(), CameraID: pb.GetCameraId(),
		TS: pb.GetTsMs(), JobID: pb.GetJobId(), TenantID: pb.GetTenantId(), Detections: make([]Detection, len(pb.GetDetections()))}
	for i, d := range pb.GetDetections() {
		bb, ft, w, v := vals(d.GetBboxDpx(), 4, 10), vals(d.GetFootDpx(), 2, 10), vals(d.GetWorldMm(), 2, 1000), vals(d.GetVelMmS(), 2, 1000)
		b.Detections[i] = Detection{
			TrackID: d.GetTrackId(),
			BBox:    [4]float64{bb[0], bb[1], bb[2], bb[3]},
			Conf:    float64(d.GetConfPermille()) / 1000,
			Foot:    [2]float64{ft[0], ft[1]},
			World:   [2]float64{w[0], w[1]},
			Vel:     [2]float64{v[0], v[1]},
			Owned:   d.GetOwned(),
		}
	}
	return b
}

// EncodeBatch serialises a batch in format f. REQ-007-2
func EncodeBatch(b DetectionBatch, f Format) ([]byte, error) {
	if f == FormatJSON {
		return json.Marshal(b)
	}
	return proto.Marshal(toPB(b))
}

// DecodeBatch parses a batch, choosing the format by content type. REQ-007-3
func DecodeBatch(contentType string, data []byte) (DetectionBatch, error) {
	var b DetectionBatch
	if !isProto(contentType) {
		err := json.Unmarshal(data, &b)
		return b, err
	}
	var pb eventsv1.DetectionBatch
	if err := proto.Unmarshal(data, &pb); err != nil {
		return b, err
	}
	return fromPB(&pb), nil
}

var kindToPB = map[string]eventsv1.ControlKind{ControlJobEnd: eventsv1.ControlKind_CONTROL_KIND_JOB_END}

// EncodeControl serialises a control message in format f. REQ-007-2
func EncodeControl(c Control, f Format) ([]byte, error) {
	if f == FormatJSON {
		return json.Marshal(c)
	}
	k, ok := kindToPB[c.Kind]
	if !ok {
		return nil, fmt.Errorf("unknown control kind %q", c.Kind)
	}
	return proto.Marshal(&eventsv1.Control{V: uint32(c.V), Kind: k, SiteId: c.SiteID, FloorId: c.FloorID,
		JobId: c.JobID, FromMs: c.FromMS, ToMs: c.ToMS, TenantId: c.TenantID})
}

// DecodeControl parses a control message, choosing the format by content type. REQ-007-3
func DecodeControl(contentType string, data []byte) (Control, error) {
	var c Control
	if !isProto(contentType) {
		err := json.Unmarshal(data, &c)
		return c, err
	}
	var pb eventsv1.Control
	if err := proto.Unmarshal(data, &pb); err != nil {
		return c, err
	}
	c = Control{V: int(pb.GetV()), SiteID: pb.GetSiteId(), FloorID: pb.GetFloorId(), JobID: pb.GetJobId(),
		FromMS: pb.GetFromMs(), ToMS: pb.GetToMs(), TenantID: pb.GetTenantId()}
	for k, v := range kindToPB {
		if v == pb.GetKind() {
			c.Kind = k
		}
	}
	if c.Kind == "" {
		return c, fmt.Errorf("unknown control kind %v", pb.GetKind())
	}
	return c, nil
}

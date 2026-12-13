package events

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// typicalBatch has 15 detections with values at REQ-004-8 precision, like pipeline output.
func typicalBatch() DetectionBatch {
	r := rand.New(rand.NewSource(7))
	q := func(v, s float64) float64 { return float64(int64(v*s+0.5)) / s }
	b := DetectionBatch{V: SchemaVersion, SiteID: "main-campus", FloorID: "library-g", CameraID: "cam-hall-nw",
		TS: 1796644800123, JobID: "rp-20261207T0800-a1b2c3"}
	for i := 0; i < 15; i++ {
		x1, y1 := q(r.Float64()*1200, 10), q(r.Float64()*600, 10)
		b.Detections = append(b.Detections, Detection{
			TrackID: uint64(100 + i),
			// Final values are rounded, as pipeline.px/mm do (REQ-004-8); sums of rounded values are not.
			BBox:  [4]float64{x1, y1, q(x1+40+r.Float64()*30, 10), q(y1+90+r.Float64()*60, 10)},
			Conf:  q(0.4+r.Float64()*0.6, 1000),
			Foot:  [2]float64{q(x1+20.5, 10), q(y1+120.3, 10)},
			World: [2]float64{q(r.Float64()*60, 1000), q(r.Float64()*40, 1000)},
			Vel:   [2]float64{q(r.Float64()*2-1, 1000), -q(r.Float64(), 1000)},
			Owned: i%3 != 0,
		})
	}
	return b
}

// REQ-007-2, REQ-007-4: every field survives a protobuf round trip.
func TestBatchRoundTrip(t *testing.T) {
	for _, b := range []DetectionBatch{typicalBatch(), {V: 1, SiteID: "s", FloorID: "f", CameraID: "c", TS: 1, Detections: []Detection{}}} {
		data, err := EncodeBatch(b, FormatProto)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeBatch(ContentTypeProto, data)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, b) {
			t.Fatalf("round trip changed the batch:\n got %+v\nwant %+v", got, b)
		}
	}
}

// REQ-007-2: control messages round trip; unknown kinds are rejected.
func TestControlRoundTrip(t *testing.T) {
	c := Control{V: SchemaVersion, Kind: ControlJobEnd, SiteID: "main-campus", FloorID: "library-g",
		JobID: "rp-x", FromMS: 1796630400000, ToMS: 1796659200000}
	data, err := EncodeControl(c, FormatProto)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeControl(ContentTypeProto, data)
	if err != nil || got != c {
		t.Fatalf("got %+v %v", got, err)
	}
	if _, err := EncodeControl(Control{Kind: "bogus"}, FormatProto); err == nil {
		t.Fatal("unknown kind encoded")
	}
}

// REQ-007-4: a typical batch in protobuf is at most 50% of its JSON size.
func TestProtobufSmallerThanJSON(t *testing.T) {
	b := typicalBatch()
	pb, _ := EncodeBatch(b, FormatProto)
	js, _ := EncodeBatch(b, FormatJSON)
	ratio := float64(len(pb)) / float64(len(js))
	t.Logf("15 detections: protobuf %d B, JSON %d B (%.0f%%)", len(pb), len(js), ratio*100)
	if ratio > 0.5 {
		t.Fatalf("protobuf is %.0f%% of JSON, want ≤ 50%%", ratio*100)
	}
}

// REQ-007-3: messages without a header or with application/json decode as legacy JSON.
func TestDecodeAcceptsLegacyJSON(t *testing.T) {
	b := typicalBatch()
	legacy, _ := json.Marshal(b)
	for _, ct := range []string{"", ContentTypeJSON} {
		got, err := DecodeBatch(ct, legacy)
		if err != nil || !reflect.DeepEqual(got, b) {
			t.Fatalf("content type %q: %v", ct, err)
		}
	}
	ctl, _ := json.Marshal(Control{V: 1, Kind: ControlJobEnd, JobID: "j"})
	if c, err := DecodeControl("", ctl); err != nil || c.Kind != ControlJobEnd || c.JobID != "j" {
		t.Fatalf("legacy control: %+v %v", c, err)
	}
	if _, err := DecodeBatch(ContentTypeProto, legacy); err == nil {
		t.Fatal("JSON bytes under a protobuf header should fail to decode")
	}
	if f, err := ParseFormat("json"); err != nil || f.ContentType() != ContentTypeJSON {
		t.Fatal("ParseFormat json")
	}
	if _, err := ParseFormat("xml"); err == nil {
		t.Fatal("ParseFormat accepted xml")
	}
}

// REQ-017-9: the tenant survives protobuf and JSON round trips; messages without it (older
// producers) still decode, with an empty tenant.
func TestTenantIDRoundTrip(t *testing.T) {
	b := typicalBatch()
	b.TenantID = "ned"
	for _, f := range []Format{FormatProto, FormatJSON} {
		data, err := EncodeBatch(b, f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeBatch(f.ContentType(), data)
		if err != nil || got.TenantID != "ned" || !reflect.DeepEqual(got, b) {
			t.Fatalf("%s batch: %+v %v", f, got.TenantID, err)
		}
	}
	c := Control{V: SchemaVersion, Kind: ControlJobEnd, FloorID: "f", JobID: "j", TenantID: "ned"}
	for _, f := range []Format{FormatProto, FormatJSON} {
		data, _ := EncodeControl(c, f)
		if got, err := DecodeControl(f.ContentType(), data); err != nil || got != c {
			t.Fatalf("%s control: %+v %v", f, got, err)
		}
	}
	old := []byte(`{"v":1,"site_id":"s","floor_id":"f","camera_id":"c","ts_ms":5,"detections":[]}`)
	if got, err := DecodeBatch("", old); err != nil || got.TenantID != "" || got.CameraID != "c" {
		t.Fatalf("JSON without tenant_id: %+v %v", got, err)
	}
	pb, _ := EncodeBatch(DetectionBatch{V: 1, SiteID: "s", FloorID: "f", CameraID: "c", Detections: []Detection{}}, FormatProto)
	if got, err := DecodeBatch(ContentTypeProto, pb); err != nil || got.TenantID != "" {
		t.Fatalf("protobuf without tenant_id: %+v %v", got, err)
	}
	if js, _ := EncodeBatch(DetectionBatch{V: 1}, FormatJSON); strings.Contains(string(js), "tenant_id") {
		t.Fatalf("an empty tenant is omitted from JSON: %s", js)
	}
}

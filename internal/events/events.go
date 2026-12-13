// Package events defines the message contracts between services and their NATS subjects.
// Domain structs are encoded as protobuf on the wire (codec.go, SPEC-007), legacy JSON is
// still accepted, and LiveFrame stays JSON for browsers (REQ-007-5).
package events

import "strings"

// SchemaVersion is bumped on breaking changes.
const SchemaVersion = 1

// Subjects.
const (
	DetectionStream   = "DETECTIONS"
	DetectionWildcard = "det.>"
	LiveWildcard      = "live.*"
	controlToken      = "_ctl"
)

// DetectionSubject is det.<site>.<floor>.<camera>.
func DetectionSubject(site, floor, camera string) string {
	return "det." + site + "." + floor + "." + camera
}

// ControlSubject is det.<site>.<floor>._ctl (same stream, so it is ordered after detections).
func ControlSubject(site, floor string) string {
	return "det." + site + "." + floor + "." + controlToken
}

// IsControl reports whether a subject carries control messages.
func IsControl(subject string) bool { return strings.HasSuffix(subject, "."+controlToken) }

// LiveSubject is live.<floor> (core NATS, not persisted).
func LiveSubject(floor string) string { return "live." + floor }

// Detection is one tracked person in one frame.
type Detection struct {
	TrackID uint64     `json:"track_id"`
	BBox    [4]float64 `json:"bbox"`
	Conf    float64    `json:"conf"`
	Foot    [2]float64 `json:"foot_px"`
	World   [2]float64 `json:"world"` // floor metres
	Vel     [2]float64 `json:"vel"`   // m/s
	Owned   bool       `json:"owned"` // camera owns this map cell (ADR-006)
}

// DetectionBatch is one camera frame's output. Published even when empty so that
// downstream watermarks keep advancing.
type DetectionBatch struct {
	V          int         `json:"v"`
	SiteID     string      `json:"site_id"`
	FloorID    string      `json:"floor_id"`
	CameraID   string      `json:"camera_id"`
	TS         int64       `json:"ts_ms"`
	JobID      string      `json:"job_id,omitempty"`
	Detections []Detection `json:"detections"`
	TenantID   string      `json:"tenant_id,omitempty"` // SPEC-017 REQ-017-9
}

// Control kinds.
const ControlJobEnd = "job_end"

// Control is an out-of-band message on the control subject.
type Control struct {
	V        int    `json:"v"`
	Kind     string `json:"kind"`
	SiteID   string `json:"site_id"`
	FloorID  string `json:"floor_id"`
	JobID    string `json:"job_id"`
	FromMS   int64  `json:"from_ms"`
	ToMS     int64  `json:"to_ms"`
	TenantID string `json:"tenant_id,omitempty"` // SPEC-017 REQ-017-9
}

// ZoneCount is a zone's occupancy in a live frame.
type ZoneCount struct {
	ZoneID   string `json:"zone_id"`
	Name     string `json:"name"`
	Count    int    `json:"count"`
	Capacity int    `json:"capacity"`
}

// LiveFrame is one closed second of live occupancy for a floor.
type LiveFrame struct {
	V       int          `json:"v"`
	FloorID string       `json:"floor_id"`
	TS      int64        `json:"ts_ms"`
	CellM   float64      `json:"cell_m"`
	Cells   [][3]float64 `json:"cells"` // [ix, iy, count]
	Zones   []ZoneCount  `json:"zones"`
	Total   int          `json:"total"`
}

package events

// Snapshot request-reply between the api-gateway and the vision-worker (SPEC-012 REQ-012-1,
// ADR-016). Core NATS, not JetStream: a snapshot is never stored.
//
// Request: JSON SnapshotRequest on SnapshotSubject(cameraID). Only the worker runner that
// ingests the camera subscribes, so "no responders" means nobody reads it.
// Reply: JPEG bytes with HeaderSourceSize and HeaderCapturedAt, or an empty body with
// HeaderSnapshotError (one of the SnapshotErr* codes) and HeaderSnapshotMessage.

// SnapshotSubject is the request subject for one camera.
func SnapshotSubject(cameraID string) string { return "snap." + cameraID }

// SnapshotRequest asks for one frame scaled to W×H (the camera's calibrated image size).
type SnapshotRequest struct {
	W int `json:"w"`
	H int `json:"h"`
}

// Reply headers.
const (
	HeaderSourceSize      = "Source-Size" // stream resolution, "1920x1080"
	HeaderCapturedAt      = "Captured-At" // RFC 3339 with milliseconds
	HeaderSnapshotError   = "Snapshot-Error"
	HeaderSnapshotMessage = "Snapshot-Message"
)

// Snapshot error codes.
const (
	SnapshotErrUnavailable = "unavailable" // worker built without FFmpeg
	SnapshotErrTimeout     = "timeout"     // no picture decoded in time
	SnapshotErrFailed      = "failed"      // decoding or encoding failed
)

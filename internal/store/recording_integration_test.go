//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"campusvision/internal/geo"
	"campusvision/internal/recording"
)

// REQ-014-2, REQ-014-4, REQ-014-6, REQ-014-7: the recording policy, segment index, stats and
// storage round-trip through Postgres, and cameras carry them.
func TestRecordingStore(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	floors, err := st.ListFloorIDs(ctx)
	if err != nil || len(floors) == 0 {
		t.Skipf("no floors (seed the database): %v", err)
	}
	id := fmt.Sprintf("it-rec-%d", time.Now().UnixNano()%1e9)
	t.Cleanup(func() {
		_, _ = st.Pool.Exec(context.Background(), `DELETE FROM recordings WHERE camera_id=$1`, id)
		_, _ = st.Pool.Exec(context.Background(), `DELETE FROM recording_stats WHERE camera_id=$1`, id)
		_, _ = st.Pool.Exec(context.Background(), `DELETE FROM cameras WHERE id=$1`, id)
	})
	row := CameraRow{ID: id, FloorID: floors[0], Name: id, StreamURL: "rtsp://192.0.2.1/s", AnalyticsFPS: 5, MaxRangeM: 10,
		Position: geo.Point{X: 1, Y: 1}, Homography: geo.Homography{1, 0, 0, 0, 1, 0, 0, 0, 1}, ImageW: 640, ImageH: 360}
	if err := st.UpsertCamera(ctx, row, RawFOV{}); err != nil {
		t.Fatal(err)
	}
	c, err := st.GetCamera(ctx, id)
	if err != nil || c.Recording == nil || c.Recording.Mode != recording.Off || !c.Recording.CanRecord || c.Recording.PolicySetAt != nil {
		t.Fatalf("new camera: %+v %v", c.Recording, err)
	}
	p := recording.Policy{Mode: recording.Scheduled, RetentionDays: 30,
		Schedule: []recording.Window{{Days: []string{"mon", "fri"}, From: "22:00", To: "06:00"}}}
	if err := st.SetRecordingPolicy(ctx, id, p); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRecordingPolicy(ctx, "no-such-camera", p); err != ErrNotFound {
		t.Fatalf("unknown camera: %v", err)
	}
	c, _ = st.GetCamera(ctx, id)
	if c.Recording.Mode != recording.Scheduled || c.Recording.RetentionDays != 30 || len(c.Recording.Schedule) != 1 ||
		c.Recording.Schedule[0].To != "06:00" || c.Recording.PolicySetAt == nil || c.Recording.Timezone == "" {
		t.Fatalf("policy %+v", c.Recording)
	}
	pols, err := st.RecordingPolicies(ctx)
	if err != nil || pols[id].RetentionDays != 30 {
		t.Fatalf("policies: %v %v", pols[id], err)
	}
	cams, err := st.ListStreamCameras(ctx)
	found := false
	for _, sc := range cams {
		if sc.ID == id {
			found = sc.Recording.Mode == recording.Scheduled && sc.Timezone != ""
		}
	}
	if err != nil || !found {
		t.Fatalf("stream cameras: %v", err)
	}
	// Retention days NULL again follows the default.
	if err := st.SetRecordingPolicy(ctx, id, recording.Policy{Mode: recording.Continuous}); err != nil {
		t.Fatal(err)
	}
	if c, _ = st.GetCamera(ctx, id); c.Recording.RetentionDays != 0 || c.Recording.Schedule != nil {
		t.Fatalf("default retention: %+v", c.Recording.Policy)
	}

	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		s := t0.Add(time.Duration(i) * time.Minute)
		if err := st.UpsertSegment(ctx, recording.Segment{CameraID: id, Path: fmt.Sprintf("cam/%s/%d.mp4", id, i), TStart: s,
			TEnd: s.Add(time.Minute), Bytes: 1000, ModTime: s.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	segs, err := st.CameraSegments(ctx, id, t0.Add(90*time.Second), t0.Add(time.Hour))
	if err != nil || len(segs) != 2 || !segs[0].TStart.Equal(t0.Add(time.Minute)) {
		t.Fatalf("segments in range: %+v %v", segs, err)
	}
	if err := st.DeleteSegments(ctx, []string{fmt.Sprintf("cam/%s/0.mp4", id)}); err != nil {
		t.Fatal(err)
	}
	all, _ := st.ListSegments(ctx)
	n := 0
	for _, s := range all {
		if s.CameraID == id {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d segments after delete", n)
	}

	// Stats and storage. WriteStats replaces the table; recorder-index rewrites it every minute.
	_, before, err := st.RecordingStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	end := t0.Add(3 * time.Minute)
	if err := st.WriteStats(ctx, append(before, recording.Stats{CameraID: id, LastSegmentEnd: &end, Bytes: 2000, BytesPerDay: 500})); err != nil {
		t.Fatal(err)
	}
	c, _ = st.GetCamera(ctx, id)
	if c.Recording.LastSegmentEnd == nil || !c.Recording.LastSegmentEnd.Equal(end) || c.Recording.Bytes != 2000 || c.Recording.BytesPerDay != 500 {
		t.Fatalf("camera stats %+v", c.Recording)
	}
	if err := st.WriteStorage(ctx, recording.Storage{TotalBytes: 5e12, FreeBytes: 1e12, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	vol, stats, err := st.RecordingStorage(ctx)
	if err != nil || vol == nil || vol.TotalBytes != 5e12 || len(stats) != len(before)+1 {
		t.Fatalf("storage %+v %d %v", vol, len(stats), err)
	}
	if err := st.WriteStats(ctx, before); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.HasMigration(ctx, "0007_recording"); err != nil || !ok {
		t.Fatalf("HasMigration: %v %v", ok, err)
	}
}

package mapsvc

import (
	"context"
	"errors"
	"testing"

	"campusvision/internal/recording"
	"campusvision/internal/store"
)

// REQ-014-2: the policy is validated (400), only a real camera with a stream may record (409),
// and off is always allowed.
func TestRecordingPolicyValidation(t *testing.T) {
	week := []recording.Window{{Days: []string{"mon", "tue"}, From: "07:00", To: "19:00"}}
	night := []recording.Window{{Days: []string{"fri"}, From: "22:00", To: "06:00"}}
	invalidCases := map[string]recording.Policy{
		"unknown mode":            {Mode: "sometimes"},
		"empty mode":              {},
		"scheduled without plan":  {Mode: recording.Scheduled},
		"schedule with continous": {Mode: recording.Continuous, Schedule: week},
		"schedule with off":       {Mode: recording.Off, Schedule: week},
		"bad day":                 {Mode: recording.Scheduled, Schedule: []recording.Window{{Days: []string{"monday"}, From: "07:00", To: "08:00"}}},
		"repeated day":            {Mode: recording.Scheduled, Schedule: []recording.Window{{Days: []string{"mon", "mon"}, From: "07:00", To: "08:00"}}},
		"no days":                 {Mode: recording.Scheduled, Schedule: []recording.Window{{From: "07:00", To: "08:00"}}},
		"bad from":                {Mode: recording.Scheduled, Schedule: []recording.Window{{Days: []string{"mon"}, From: "7:00", To: "08:00"}}},
		"24:00 as start":          {Mode: recording.Scheduled, Schedule: []recording.Window{{Days: []string{"mon"}, From: "24:00", To: "08:00"}}},
		"minute 60":               {Mode: recording.Scheduled, Schedule: []recording.Window{{Days: []string{"mon"}, From: "07:60", To: "08:00"}}},
		"empty window":            {Mode: recording.Scheduled, Schedule: []recording.Window{{Days: []string{"mon"}, From: "08:00", To: "08:00"}}},
		"retention 0 explicit -1": {Mode: recording.Continuous, RetentionDays: -1},
		"retention 366":           {Mode: recording.Continuous, RetentionDays: 366},
	}
	real := store.Camera{ID: "cam-1", StreamURL: "rtsp://10.0.0.1/s"}
	for name, p := range invalidCases {
		f := &fakeStore{cam: real}
		if _, err := New(f).SetRecordingPolicy(context.Background(), "cam-1", p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
		if len(f.writes) != 0 {
			t.Errorf("%s: stored an invalid policy", name)
		}
	}
	for name, p := range map[string]recording.Policy{
		"off":              {Mode: recording.Off},
		"continuous":       {Mode: recording.Continuous},
		"retention 1":      {Mode: recording.Continuous, RetentionDays: 1},
		"retention 365":    {Mode: recording.Continuous, RetentionDays: 365},
		"weekday schedule": {Mode: recording.Scheduled, Schedule: week},
		"over midnight":    {Mode: recording.Scheduled, Schedule: night},
		"until 24:00":      {Mode: recording.Scheduled, Schedule: []recording.Window{{Days: []string{"sun"}, From: "18:00", To: "24:00"}}},
	} {
		f := &fakeStore{cam: real}
		c, err := New(f).SetRecordingPolicy(context.Background(), "cam-1", p)
		if err != nil || c.Recording == nil || c.Recording.Mode != p.Mode {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, cam := range map[string]store.Camera{
		"simulated": {ID: "cam-1", Simulated: true},
		"no stream": {ID: "cam-1"},
	} {
		f := &fakeStore{cam: cam}
		if _, err := New(f).SetRecordingPolicy(context.Background(), "cam-1", recording.Policy{Mode: recording.Continuous}); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: want ErrConflict, got %v", name, err)
		}
		if _, err := New(f).SetRecordingPolicy(context.Background(), "cam-1", recording.Policy{Mode: recording.Off}); err != nil {
			t.Errorf("%s: off must be allowed: %v", name, err)
		}
	}
	if _, err := New(&fakeStore{cam: real}).SetRecordingPolicy(context.Background(), "nope", recording.Policy{Mode: recording.Off}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown camera: %v", err)
	}
}

package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/nats-io/nats.go"

	"campusvision/internal/events"
)

type fakeRequester struct {
	reply *nats.Msg
	err   error
	got   *nats.Msg
}

func (f *fakeRequester) RequestMsgWithContext(_ context.Context, m *nats.Msg) (*nats.Msg, error) {
	f.got = m
	return f.reply, f.err
}

func errReply(code string) *nats.Msg {
	return &nats.Msg{Header: nats.Header{events.HeaderSnapshotError: {code}, events.HeaderSnapshotMessage: {"why"}}}
}

// REQ-012-1: worker and transport failures map to distinct HTTP statuses; success carries metadata.
func TestSnapshotErrors(t *testing.T) {
	cases := []struct {
		name string
		f    *fakeRequester
		want int
	}{
		{"nobody ingests the camera", &fakeRequester{err: nats.ErrNoResponders}, http.StatusServiceUnavailable},
		{"request timed out", &fakeRequester{err: context.DeadlineExceeded}, http.StatusGatewayTimeout},
		{"worker without FFmpeg", &fakeRequester{reply: errReply(events.SnapshotErrUnavailable)}, http.StatusServiceUnavailable},
		{"no picture in time", &fakeRequester{reply: errReply(events.SnapshotErrTimeout)}, http.StatusGatewayTimeout},
		{"decode failed", &fakeRequester{reply: errReply(events.SnapshotErrFailed)}, http.StatusBadGateway},
	}
	for _, c := range cases {
		_, err := fetchSnapshot(context.Background(), c.f, "cam-1", 640, 360)
		var se *snapshotError
		if !errors.As(err, &se) || se.status != c.want {
			t.Fatalf("%s: got %v, want status %d", c.name, err, c.want)
		}
	}
	ok := &fakeRequester{reply: &nats.Msg{Data: []byte{0xff, 0xd8}, Header: nats.Header{
		events.HeaderSourceSize: {"1920x1080"}, events.HeaderCapturedAt: {"2026-12-07T10:00:00Z"}}}}
	snap, err := fetchSnapshot(context.Background(), ok, "cam-1", 640, 360)
	if err != nil || len(snap.jpeg) != 2 || snap.sourceSize != "1920x1080" || snap.capturedAt == "" {
		t.Fatalf("success: %+v %v", snap, err)
	}
	if ok.got.Subject != "snap.cam-1" || string(ok.got.Data) != `{"w":640,"h":360}` {
		t.Fatalf("request %s %s", ok.got.Subject, ok.got.Data)
	}
}

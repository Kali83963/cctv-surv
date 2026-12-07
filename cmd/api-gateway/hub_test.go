package main

import "testing"

// REQ-005-5: subscribers receive frames for their floor only, and late joiners get the latest frame.
func TestHubFanOut(t *testing.T) {
	h := newHub()
	a, latest, cancelA := h.subscribe("f1")
	if latest != nil {
		t.Fatal("no latest frame expected yet")
	}
	b, _, cancelB := h.subscribe("f2")
	h.broadcast("f1", []byte("x"))
	if got := string(<-a); got != "x" {
		t.Fatalf("got %q", got)
	}
	select {
	case <-b:
		t.Fatal("f2 subscriber got f1 frame")
	default:
	}
	_, latest, cancelC := h.subscribe("f1")
	if string(latest) != "x" {
		t.Fatal("late joiner did not get latest frame")
	}
	cancelA()
	cancelB()
	cancelC()
	for i := 0; i < 20; i++ { // no subscribers, full buffers: must never block
		h.broadcast("f1", []byte("y"))
	}
}

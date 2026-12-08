package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeMediaMTX implements the /v3/config/paths endpoints over an in-memory map.
type fakeMediaMTX struct {
	mu     sync.Mutex
	paths  map[string]PathConf
	calls  []string
	redact bool // list sources the way MediaMTX does: credentials replaced by <redacted>
}

func (f *fakeMediaMTX) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	f.calls = append(f.calls, r.Method+" "+p)
	cut := func(prefix string) (string, bool) { return strings.CutPrefix(p, prefix) }
	switch {
	case r.Method == http.MethodGet && p == "/v3/config/paths/list":
		var items []PathConf
		for n, c := range f.paths {
			c.Name = n
			if f.redact {
				if scheme, rest, ok := strings.Cut(c.Source, "://"); ok {
					if at := strings.IndexByte(rest, '@'); at >= 0 {
						c.Source = scheme + "://<redacted>:<redacted>@" + rest[at+1:]
					}
				}
			}
			items = append(items, c)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pageCount": 1, "itemCount": len(items), "items": items})
	case r.Method == http.MethodPost:
		name, ok := cut("/v3/config/paths/add/")
		if _, exists := f.paths[name]; !ok || exists {
			http.Error(w, `{"error":"path already exists"}`, http.StatusBadRequest)
			return
		}
		var c PathConf
		_ = json.NewDecoder(r.Body).Decode(&c)
		f.paths[name] = c
	case r.Method == http.MethodPatch:
		name, _ := cut("/v3/config/paths/patch/")
		if _, exists := f.paths[name]; !exists {
			http.Error(w, `{"error":"path not found"}`, http.StatusNotFound)
			return
		}
		var c PathConf
		_ = json.NewDecoder(r.Body).Decode(&c)
		f.paths[name] = c
	case r.Method == http.MethodDelete:
		name, _ := cut("/v3/config/paths/delete/")
		delete(f.paths, name)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeMediaMTX) writes() int {
	n := 0
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET") {
			n++
		}
	}
	return n
}

// REQ-009-2: add missing, patch changed, delete removed, leave unmanaged paths alone; idempotent.
func TestSyncAddsPatchesDeletes(t *testing.T) {
	fake := &fakeMediaMTX{paths: map[string]PathConf{
		"testcam":     {Source: "publisher"},
		"cam/old":     {Source: "rtsp://10.0.0.9/old"},
		"cam/changed": {Source: "rtsp://10.0.0.2/a"},
		"cam/same":    {Source: "rtsp://10.0.0.3/s", RTSPTransport: "tcp"},
	}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	c := New(srv.URL)
	want := map[string]string{
		"new":     "rtsp://10.0.0.1/stream1",
		"changed": "rtsp://10.0.0.2/b",
		"same":    "rtsp://10.0.0.3/s",
	}
	res, err := c.Sync(context.Background(), want)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Added, ",") != "cam/new" || strings.Join(res.Patched, ",") != "cam/changed" ||
		strings.Join(res.Deleted, ",") != "cam/old" {
		t.Fatalf("unexpected result %+v", res)
	}
	if fake.paths["testcam"].Source != "publisher" {
		t.Fatal("unmanaged path was modified")
	}
	if got := fake.paths["cam/new"]; got.Source != want["new"] || got.SourceOnDemand || got.RTSPTransport != "tcp" {
		t.Fatalf("cam/new conf %+v", got)
	}
	if fake.paths["cam/changed"].Source != want["changed"] {
		t.Fatal("cam/changed not patched")
	}

	before := fake.writes()
	res, err = c.Sync(context.Background(), want)
	if err != nil || res.Changed() || fake.writes() != before {
		t.Fatalf("second sync not idempotent: %+v err=%v", res, err)
	}
}

// REQ-008-5: API errors name the path but never echo the source URL.
func TestSyncErrorDoesNotLeakSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"pageCount":1,"items":[]}`))
			return
		}
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	_, err := New(srv.URL).Sync(context.Background(), map[string]string{"a": "rtsp://user:secret@10.0.0.1/s"})
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "cam/a") {
		t.Fatalf("error %v", err)
	}
}

// REQ-009-2, REQ-008-5: MediaMTX redacts credentials when listing; sync must still be idempotent,
// a password change must still be applied, and a fresh client (gateway restart) re-applies once.
func TestSyncWithRedactedCredentials(t *testing.T) {
	fake := &fakeMediaMTX{paths: map[string]PathConf{}, redact: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	c := New(srv.URL)
	want := map[string]string{"sec": "rtsp://user:pw1@10.0.0.7/s"}
	if res, err := c.Sync(context.Background(), want); err != nil || len(res.Added) != 1 {
		t.Fatalf("add: %+v %v", res, err)
	}
	if res, err := c.Sync(context.Background(), want); err != nil || res.Changed() {
		t.Fatalf("redacted source caused a change: %+v %v", res, err)
	}
	want["sec"] = "rtsp://user:pw2@10.0.0.7/s"
	if res, _ := c.Sync(context.Background(), want); len(res.Patched) != 1 || fake.paths["cam/sec"].Source != want["sec"] {
		t.Fatalf("password change not applied: %+v", res)
	}
	fresh := New(srv.URL)
	if res, _ := fresh.Sync(context.Background(), want); len(res.Patched) != 1 {
		t.Fatalf("restarted client should re-apply once: %+v", res)
	}
	if res, _ := fresh.Sync(context.Background(), want); res.Changed() {
		t.Fatalf("then be stable: %+v", res)
	}
}

//go:build ffmpeg

package decode

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"campusvision/internal/recording"
	"campusvision/internal/source"
)

// REQ-014-8: every segment the relay records decodes with this package from its first frame to
// its last: each sample is one picture, and none fails. The fixtures are MediaMTX recordings
// (internal/recording/testdata).
func TestSegmentDecodes(t *testing.T) {
	files, _ := filepath.Glob("../recording/testdata/*.mp4")
	if len(files) == 0 {
		t.Fatal("no recording fixtures")
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		seg, err := recording.ReadFile(data)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		v := seg.Video()
		if v == nil || v.Codec != "avc1" || len(v.SPS) == 0 || len(v.PPS) == 0 {
			t.Fatalf("%s: video track %+v", f, v)
		}
		d, err := New(source.CodecH264, 160, 120)
		if err != nil {
			t.Fatal(err)
		}
		pictures := 0
		t0 := time.Unix(1796644800, 0)
		for i, s := range v.Samples {
			au, err := recording.SplitAVCC(s.Payload)
			if err != nil {
				t.Fatalf("%s sample %d: %v", f, i, err)
			}
			if i == 0 {
				if !s.Sync {
					t.Fatalf("%s does not start with a key frame", f)
				}
				au = append(append(append([][]byte{}, v.SPS...), v.PPS...), au...)
			}
			img, err := d.Decode(source.Frame{AU: au, KeyFrame: s.Sync, PTS: t0.Add(time.Duration(i) * 100 * time.Millisecond)}, true)
			if err != nil {
				t.Fatalf("%s sample %d: %v", f, i, err)
			}
			if img != nil {
				pictures++
				if img.SrcW != 320 || img.SrcH != 240 {
					t.Fatalf("%s: source %dx%d", f, img.SrcW, img.SrcH)
				}
			}
		}
		d.Close()
		if len(v.Samples) < 15 || pictures != len(v.Samples) {
			t.Fatalf("%s: %d samples, %d pictures", f, len(v.Samples), pictures)
		}
	}
}

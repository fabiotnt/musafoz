package cli

import (
	"encoding/binary"
	"encoding/json"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabiotnt/musafoz/internal/testimages"
)

func TestParseBitrate(t *testing.T) {
	for in, want := range map[string]int{"5M": 5_000_000, "4500k": 4_500_000, "2.5M": 2_500_000, "800000": 800_000} {
		if got, err := parseBitrate(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "fast", "-1M", "50k", "500M"} {
		if _, err := parseBitrate(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestWebFlagErrors(t *testing.T) {
	src := writeFile(t, filepath.Join(t.TempDir(), "a.jpg"), phoneJPEG())
	cases := map[string][]string{
		"--output is required":             {"web", src},
		"--skip-existing needs --metadata": {"web", src, "--output", "o", "--skip-existing"},
		"--video-bitrate":                  {"web", src, "--output", "o", "--video-bitrate", "fast"},
		"--video-size is LONGxSHORT":       {"web", src, "--output", "o", "--video-size", "1080x1920"},
		"--frames must be 1 to 100":        {"web", src, "--output", "o", "--frames", "0"},
		"--frame-spacing":                  {"web", src, "--output", "o", "--frame-spacing", "NaN"},
		"--thumb-quality":                  {"web", "batch", "list.txt", "--output", "o", "--thumb-quality", "101"},
		"[overwrite skip-existing]":        {"web", src, "--output", "o", "--metadata", "m", "--overwrite", "--skip-existing"},
	}
	for want, args := range cases {
		r := run(t, nil, args...)
		if r.err == nil || !strings.Contains(r.err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", args, r.err, want)
		}
	}
}

// web batch --jsonl reports each line with its UUID and leaves GPS and
// camera data to the private metadata files.
func TestWebBatchJSONL(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "General", "phone.jpg"), phoneJPEG())
	writeFile(t, filepath.Join(dir, "Favorites", "phone.jpg"), phoneJPEG())
	shot := testimages.WithPNGChunks(testimages.PNG(testimages.Halves(40, 80, color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 0, 255, 255}), nil),
		[2][]byte{[]byte("iTXt"), testimages.PNGXMP(testimages.ScreenshotXMP("2024-09-27T08:37:55"))})
	writeFile(t, filepath.Join(dir, "Screenshots", "shot.png"), shot)
	list := writeFile(t, filepath.Join(dir, "list.txt"), []byte("General/phone.jpg\nmissing.heic\nFavorites/phone.jpg\nScreenshots/shot.png\n"))
	// Media and records share one directory, as in the bucket.
	out := filepath.Join(dir, "web")
	meta := out
	r := run(t, nil, "web", "batch", list, "--output", out, "--metadata", meta, "--jsonl")
	if r.err == nil || r.err.Error() != "1 of 4 list lines failed" {
		t.Errorf("err = %v", r.err)
	}
	for _, leak := range []string{"GPS", "gps", "iPhone", "Apple"} {
		if strings.Contains(r.stdout, leak) {
			t.Errorf("report contains %q", leak)
		}
	}
	var recs []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(r.stdout), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%v: %s", err, l)
		}
		recs = append(recs, m)
	}
	if len(recs) != 4 {
		t.Fatalf("%d records:\n%s", len(recs), r.stdout)
	}
	status := func(i int) string { return recs[i]["status"].(string) }
	if status(0) != "ok" || status(1) != "error" || status(2) != "duplicate" || status(3) != "ok" {
		t.Errorf("statuses %s %s %s %s", status(0), status(1), status(2), status(3))
	}
	if recs[0]["uuid"] != recs[2]["uuid"] || recs[0]["kind"] != "image" || recs[0]["source_width"] != 32.0 || recs[0]["date_source"] != "DateTimeOriginal" {
		t.Errorf("phone records %v %v", recs[0], recs[2])
	}
	if recs[3]["date"] != "2024-09-27T08:37:55" || recs[3]["date_source"] != "XMP photoshop:DateCreated" || recs[3]["screenshot"] != true {
		t.Errorf("screenshot record %v", recs[3])
	}
	data, err := os.ReadFile(filepath.Join(meta, recs[0]["uuid"].(string)+".json"))
	if err != nil || !strings.Contains(string(data), `"gps"`) || !strings.Contains(string(data), "General/phone.jpg") ||
		!strings.Contains(string(data), `"xmp"`) && recs[0]["kind"] != "image" {
		t.Errorf("metadata %v:\n%.300s", err, data)
	}
	shotMeta, _ := os.ReadFile(filepath.Join(meta, recs[3]["uuid"].(string)+".json"))
	if !strings.Contains(string(shotMeta), `"photoshop:DateCreated": "2024-09-27T08:37:55"`) {
		t.Errorf("screenshot record lost its XMP:\n%.400s", shotMeta)
	}
	// The media files carry no metadata.
	entries, _ := os.ReadDir(out)
	media := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jpg") {
			media++
			raw, _ := os.ReadFile(filepath.Join(out, e.Name()))
			for _, leak := range []string{"Exif", "GPS", "iPhone", "xmpmeta", "ICC_PROFILE"} {
				if strings.Contains(string(raw), leak) {
					t.Errorf("%s contains %q", e.Name(), leak)
				}
			}
		}
	}
	if media != 4 {
		t.Errorf("%d media files", media)
	}

	// Running again with --skip-existing reuses every result.
	r = run(t, nil, "web", "batch", list, "--output", out, "--metadata", meta, "--skip-existing", "--jsonl")
	if strings.Count(r.stdout, `"status":"exists"`) != 2 || strings.Count(r.stdout, `"status":"duplicate"`) != 1 {
		t.Errorf("second run:\n%s", r.stdout)
	}
	_ = binary.BigEndian
}

func TestWebBatchParallelDownloads(t *testing.T) {
	payload := phoneJPEG()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(payload)
	}))
	defer server.Close()

	dir := t.TempDir()
	list := writeFile(t, filepath.Join(dir, "list.txt"), []byte(server.URL+"/a.jpg\n"+server.URL+"/b.jpg\nmissing.jpg\n"))
	r := run(t, nil, "web", "batch", list, "--output", filepath.Join(dir, "web"), "--jobs", "3", "--jsonl")
	if r.err == nil || r.err.Error() != "1 of 3 list lines failed" {
		t.Fatalf("err = %v", r.err)
	}
	for _, status := range []string{"ok", "duplicate", "error"} {
		if got := strings.Count(r.stdout, `"status":"`+status+`"`); got != 1 {
			t.Errorf("%s appeared %d times in %s", status, got, r.stdout)
		}
	}
}

func TestBatchThreads(t *testing.T) {
	cases := []struct{ jobs, threads, cpus, want int }{
		{1, 0, 8, 0}, {5, 0, 6, 1}, {2, 0, 8, 4}, {3, 0, 8, 2}, {16, 0, 4, 1}, {4, 3, 8, 3},
	}
	for _, c := range cases {
		if got := batchThreads(c.jobs, c.threads, c.cpus); got != c.want {
			t.Errorf("batchThreads(%d, %d, %d) = %d, want %d", c.jobs, c.threads, c.cpus, got, c.want)
		}
	}
}

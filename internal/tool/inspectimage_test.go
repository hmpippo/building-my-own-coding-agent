package tool

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
)

type fakeImageDescriber struct {
	mu      sync.Mutex
	model   string
	reply   string
	err     error
	calls   int
	prompts []string
	inputs  []provider.ImageInput
}

func (f *fakeImageDescriber) DescribeImage(_ context.Context, img provider.ImageInput, prompt string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.prompts = append(f.prompts, prompt)
	f.inputs = append(f.inputs, img)
	if f.err != nil {
		return "", f.err
	}
	return f.reply, nil
}

func (f *fakeImageDescriber) VisionModel() string { return f.model }

func (f *fakeImageDescriber) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func writeTestPNG(t *testing.T, path string, c color.RGBA) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestInspectImageExtractsAndCaches(t *testing.T) {
	root := t.TempDir()
	writeTestPNG(t, filepath.Join(root, "shot.png"), color.RGBA{R: 255, A: 255})
	fake := &fakeImageDescriber{model: "vl-1", reply: "A screenshot.\n\nText: HELLO"}
	tool := &InspectImageTool{
		Describer: fake,
		BaseDir:   root,
		CacheDir:  filepath.Join(root, "cache"),
	}

	first, isErr := tool.Execute(context.Background(), `{"path":"shot.png"}`)
	if isErr {
		t.Fatalf("first Execute error: %s", first)
	}
	if !strings.Contains(first, "A screenshot.") || !strings.Contains(first, "Path: shot.png") {
		t.Fatalf("first result missing extraction/header:\n%s", first)
	}
	if !strings.Contains(first, "image/png") || !strings.Contains(first, "2x2") {
		t.Fatalf("first result missing image metadata:\n%s", first)
	}
	if fake.callCount() != 1 {
		t.Fatalf("vision calls = %d, want 1", fake.callCount())
	}
	files, err := os.ReadDir(filepath.Join(root, "cache"))
	if err != nil {
		t.Fatalf("cache dir: %v", err)
	}
	if len(files) < 2 {
		t.Fatalf("cache files = %d, want json + txt", len(files))
	}

	second, isErr := tool.Execute(context.Background(), `{"path":"shot.png"}`)
	if isErr {
		t.Fatalf("second Execute error: %s", second)
	}
	if fake.callCount() != 1 {
		t.Fatalf("cache miss: vision calls = %d, want 1", fake.callCount())
	}
	if !strings.Contains(second, "cached") || !strings.Contains(second, "A screenshot.") {
		t.Fatalf("second result should be cached:\n%s", second)
	}

	// Editing the image changes the content hash and triggers a new extraction.
	writeTestPNG(t, filepath.Join(root, "shot.png"), color.RGBA{B: 255, A: 255})
	third, isErr := tool.Execute(context.Background(), `{"path":"shot.png"}`)
	if isErr {
		t.Fatalf("third Execute error: %s", third)
	}
	if fake.callCount() != 2 {
		t.Fatalf("after edit vision calls = %d, want 2", fake.callCount())
	}

	// Absolute paths resolve and use the same content cache.
	abs := filepath.Join(root, "shot.png")
	fourth, isErr := tool.Execute(context.Background(), `{"path":"`+filepath.ToSlash(abs)+`"}`)
	if isErr {
		t.Fatalf("absolute path Execute error: %s", fourth)
	}
	if fake.callCount() != 2 {
		t.Fatalf("absolute path missed cache: calls = %d, want 2", fake.callCount())
	}
}

func TestInspectImageAcceptsMentionPaths(t *testing.T) {
	root := t.TempDir()
	writeTestPNG(t, filepath.Join(root, "my shot.png"), color.RGBA{R: 255, A: 255})
	fake := &fakeImageDescriber{model: "vl-1", reply: "a spaced screenshot"}
	tool := &InspectImageTool{Describer: fake, BaseDir: root, CacheDir: filepath.Join(root, "cache")}

	out, isErr := tool.Execute(context.Background(), `{"path":"@\"my shot.png\""}`)
	if isErr {
		t.Fatalf("quoted mention path: %s", out)
	}
	if !strings.Contains(out, "Path: my shot.png") || !strings.Contains(out, "a spaced screenshot") {
		t.Fatalf("result should use the cleaned path:\n%s", out)
	}
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d, want 1", fake.callCount())
	}

	// The plain path shares the same content cache entry.
	out, isErr = tool.Execute(context.Background(), `{"path":"my shot.png"}`)
	if isErr {
		t.Fatalf("plain path: %s", out)
	}
	if fake.callCount() != 1 {
		t.Fatalf("cleaned mention path missed cache: calls = %d", fake.callCount())
	}
	if !strings.Contains(out, "cached") {
		t.Fatalf("second call should be cached:\n%s", out)
	}
}

func TestInspectImageQuestionIsCachedSeparately(t *testing.T) {
	root := t.TempDir()
	writeTestPNG(t, filepath.Join(root, "shot.png"), color.RGBA{G: 255, A: 255})
	fake := &fakeImageDescriber{model: "vl-1", reply: "answer"}
	tool := &InspectImageTool{Describer: fake, BaseDir: root, CacheDir: filepath.Join(root, "cache")}

	if out, isErr := tool.Execute(context.Background(), `{"path":"shot.png"}`); isErr {
		t.Fatalf("extract error: %s", out)
	}
	res, isErr := tool.Execute(context.Background(), `{"path":"shot.png","question":"what color is the button?"}`)
	if isErr {
		t.Fatalf("question error: %s", res)
	}
	if fake.callCount() != 2 {
		t.Fatalf("question should make a targeted call, calls = %d", fake.callCount())
	}
	if !strings.Contains(fake.prompts[1], "what color is the button?") {
		t.Fatalf("question prompt = %q", fake.prompts[1])
	}
	if strings.Contains(fake.prompts[0], "what color") {
		t.Fatalf("default extraction prompt unexpectedly includes question: %q", fake.prompts[0])
	}
	if !strings.Contains(res, "Question: what color is the button?") {
		t.Fatalf("result missing question header:\n%s", res)
	}
	// Asking the same question again hits its own cache entry.
	if _, isErr := tool.Execute(context.Background(), `{"path":"shot.png","question":"what color is the button?"}`); isErr {
		t.Fatal("cached question error")
	}
	if fake.callCount() != 2 {
		t.Fatalf("repeat question missed cache: calls = %d", fake.callCount())
	}
}

func TestInspectImageErrors(t *testing.T) {
	root := t.TempDir()
	writeTestPNG(t, filepath.Join(root, "shot.png"), color.RGBA{A: 255})
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := &fakeImageDescriber{model: "vl-1", reply: "ok"}
	tool := &InspectImageTool{Describer: fake, BaseDir: root, CacheDir: filepath.Join(root, "cache")}

	cases := []struct {
		name    string
		input   string
		wantSub string
	}{
		{"missing path field", `{}`, "path"},
		{"bad json", `{`, "invalid tool input"},
		{"missing file", `{"path":"nope.png"}`, "no such file"},
		{"directory", `{"path":"adir"}`, "directory"},
		{"not an image", `{"path":"notes.txt"}`, "not a supported image"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, isErr := tool.Execute(context.Background(), tc.input)
			if !isErr {
				t.Fatalf("expected error result, got %q", out)
			}
			if !strings.Contains(out, tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", out, tc.wantSub)
			}
		})
	}

	if fake.callCount() != 0 {
		t.Fatalf("validation errors should not call vision, calls = %d", fake.callCount())
	}

	noVision := &InspectImageTool{BaseDir: root}
	out, isErr := noVision.Execute(context.Background(), `{"path":"shot.png"}`)
	if !isErr || !strings.Contains(out, "HARNESS_VISION_MODEL") {
		t.Fatalf("nil describer = (%q, %v), want config hint", out, isErr)
	}

	failing := &InspectImageTool{
		Describer: &fakeImageDescriber{model: "vl-1", err: errors.New("backend down")},
		BaseDir:   root,
		CacheDir:  filepath.Join(root, "cache2"),
	}
	out, isErr = failing.Execute(context.Background(), `{"path":"shot.png"}`)
	if !isErr || !strings.Contains(out, "backend down") {
		t.Fatalf("failed vision call = (%q, %v), want error result", out, isErr)
	}
}

func TestInspectImageDownscalesLargeImage(t *testing.T) {
	root := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 1700, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 1700; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	f, err := os.Create(filepath.Join(root, "wide.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	fake := &fakeImageDescriber{model: "vl-1", reply: "wide image"}
	tool := &InspectImageTool{Describer: fake, BaseDir: root, CacheDir: filepath.Join(root, "cache")}
	out, isErr := tool.Execute(context.Background(), `{"path":"wide.png"}`)
	if isErr {
		t.Fatalf("Execute error: %s", out)
	}
	if !strings.Contains(out, "1568x92") {
		t.Fatalf("result missing downscaled dimensions:\n%s", out)
	}
	img2 := fake.inputs[0]
	if img2.MediaType != "image/jpeg" {
		t.Fatalf("sent media type = %q, want image/jpeg after re-encode", img2.MediaType)
	}
	if len(img2.Data) == 0 {
		t.Fatal("sent empty image data")
	}
}

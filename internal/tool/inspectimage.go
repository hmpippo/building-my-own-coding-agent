package tool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/mention"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
)

const (
	inspectImageDefaultMaxBytes = 20 << 20 // raw file size cap
	inspectImageMaxDimension    = 1568     // long edge sent to the vision model
	inspectImageMaxPayload      = 4 << 20  // encoded image budget before re-encoding
	inspectImagePromptVersion   = "v1"
)

const imageExtractionPrompt = `Inspect this image and produce a structured text record that a text-only coding agent will use in place of seeing it.

Cover, using clear headings:
1. Overview — what the image is and its main subject.
2. Visible text — transcribe all readable text verbatim (OCR), preserving line breaks and code/terminal/diff formatting. Do not translate or paraphrase it.
3. Layout and details — for UI screenshots: panels, buttons, labels, states; for diagrams/charts: nodes, arrows, labels, values; for photos: notable objects and their positions.
4. Code or data — if the image shows source code, config, tables, or error output, reproduce the important parts exactly.
5. Uncertainty — anything illegible, clipped, or inferred rather than clearly visible. Never invent text.

Be thorough on details a developer would ask about, but avoid filler.`

// DefaultImageDescriber is the vision backend used by self-registered
// InspectImageTool instances. main populates it at startup and updates it on
// /provider swaps when no explicit vision model is configured.
var DefaultImageDescriber provider.ImageDescriber

// InspectImageTool turns an image file into cached text by sending it once to
// a vision-capable model. Conversation history only ever stores the resulting
// text, so it works with text-only main models and survives compaction,
// sessions, and transcript replay unchanged.
type InspectImageTool struct {
	// Describer overrides DefaultImageDescriber (used by tests).
	Describer provider.ImageDescriber
	// CacheDir overrides <BaseDir>/.harness/image-cache.
	CacheDir string
	// BaseDir resolves relative paths and the default cache location; "" means cwd.
	BaseDir string
	// MaxBytes caps the raw image file size; <= 0 uses the default.
	MaxBytes int
}

func init() { Default.Register(&InspectImageTool{}) }

func (*InspectImageTool) Definition() api.ToolDef {
	return api.ToolDef{
		Name: "inspect_image",
		Description: "Inspect an image file (screenshot, diagram, photo) and return a text description plus " +
			"verbatim visible text/OCR. Use this whenever the user references an image path — @-mentioned, " +
			"dragged-and-dropped, or written in prose — instead of read_file. Pass the plain filesystem path " +
			"without a leading @ (for example excalidraw.png). Results are cached by file content, so calling " +
			"again is cheap. Pass question to ask about a specific detail not covered by the first extraction.",
		InputSchema: map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Plain path to the image file without a leading @ (e.g. excalidraw.png).",
			},
			"question": map[string]any{
				"type":        "string",
				"description": "Optional focused question to answer about the image (triggers a targeted vision call).",
			},
		},
		Required: []string{"path"},
	}
}

func (t *InspectImageTool) describer() provider.ImageDescriber {
	if t.Describer != nil {
		return t.Describer
	}
	return DefaultImageDescriber
}

func (t *InspectImageTool) baseDir() string {
	if t.BaseDir != "" {
		return t.BaseDir
	}
	cwd, _ := os.Getwd()
	return cwd
}

func (t *InspectImageTool) cacheDir(base string) string {
	if t.CacheDir != "" {
		return t.CacheDir
	}
	return filepath.Join(base, ".harness", "image-cache")
}

func (t *InspectImageTool) Execute(ctx context.Context, rawInput string) (string, bool) {
	var in struct {
		Path     string `json:"path"`
		Question string `json:"question"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return fmt.Sprintf("invalid tool input: %v", err), true
	}
	path := mention.CleanRef(in.Path)
	if path == "" {
		return "inspect_image: `path` is required", true
	}
	question := strings.TrimSpace(in.Question)

	describer := t.describer()
	if describer == nil {
		return "inspect_image: no vision model configured. Set HARNESS_VISION_MODEL " +
			"(and optionally HARNESS_VISION_PROVIDER), or use a vision-capable main model.", true
	}

	base := t.baseDir()
	disk := filepath.FromSlash(path)
	if !filepath.IsAbs(disk) {
		disk = filepath.Join(base, disk)
	}
	info, err := os.Stat(disk)
	if err != nil {
		return fmt.Sprintf("inspect_image: %v", err), true
	}
	if info.IsDir() {
		return fmt.Sprintf("inspect_image: %s is a directory, not an image file", path), true
	}
	maxBytes := t.MaxBytes
	if maxBytes <= 0 {
		maxBytes = inspectImageDefaultMaxBytes
	}
	if info.Size() > int64(maxBytes) {
		return fmt.Sprintf("inspect_image: %s is %d bytes, over the %d byte limit", path, info.Size(), maxBytes), true
	}
	data, err := os.ReadFile(disk)
	if err != nil {
		return fmt.Sprintf("inspect_image: %v", err), true
	}

	mediaType := http.DetectContentType(data)
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = mediaType[:i]
	}
	prepared, err := prepareImage(data, mediaType)
	if err != nil {
		return fmt.Sprintf("inspect_image: %s: %v", path, err), true
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])
	model := describer.VisionModel()
	if model == "" {
		model = "unknown"
	}
	key := inspectCacheKey(shaHex, model, inspectImagePromptVersion, question)
	dir := t.cacheDir(base)

	extraction, hit := readImageCache(dir, key, shaHex, model, question)
	txtPath := filepath.Join(dir, key+".txt")
	if hit {
		if _, err := os.Stat(txtPath); err != nil {
			_ = os.WriteFile(txtPath, []byte(extraction), 0o644)
		}
	} else {
		extraction, err = describer.DescribeImage(ctx, provider.ImageInput{
			Data:      prepared.Data,
			MediaType: prepared.MediaType,
		}, buildImagePrompt(question))
		if err != nil {
			return fmt.Sprintf("inspect_image: vision call failed: %v", err), true
		}
		extraction = strings.TrimSpace(extraction)
		if extraction == "" {
			return "inspect_image: vision model returned an empty extraction", true
		}
		entry := imageCacheEntry{
			Path:          filepath.ToSlash(path),
			FileSHA256:    shaHex,
			Model:         model,
			PromptVersion: inspectImagePromptVersion,
			Question:      question,
			Extraction:    extraction,
			CreatedAt:     time.Now().UTC(),
		}
		if p, err := writeImageCache(dir, key, entry); err == nil {
			txtPath = p
		} else {
			txtPath = ""
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", filepath.ToSlash(path))
	dims := "unknown dimensions"
	if prepared.Width > 0 && prepared.Height > 0 {
		dims = fmt.Sprintf("%dx%d", prepared.Width, prepared.Height)
	}
	fmt.Fprintf(&b, "Image: %s, %s, %d bytes, sha256:%s", prepared.MediaType, dims, len(data), shaHex[:12])
	if hit {
		b.WriteString(", cached")
	}
	b.WriteString("\n")
	if question != "" {
		fmt.Fprintf(&b, "Question: %s\n", question)
	}
	b.WriteString("\n")
	header := b.String()

	const maxResult = api.MaxToolResultBytes
	if len(header)+len(extraction) <= maxResult {
		return header + extraction, false
	}
	if txtPath == "" {
		return api.ClampText(header+extraction, maxResult), false
	}
	displayPath := filepath.ToSlash(txtPath)
	if rel, err := filepath.Rel(base, txtPath); err == nil && !strings.HasPrefix(rel, "..") {
		displayPath = filepath.ToSlash(rel)
	}
	note := fmt.Sprintf("\n\n[full extraction saved at %s — use read_file for the rest]", displayPath)
	budget := maxResult - len(header) - len(note)
	if budget < 64 {
		budget = 64
	}
	out := header + api.ClampText(extraction, budget) + note
	if len(out) > maxResult {
		out = api.ClampText(out, maxResult)
	}
	return out, false
}

func buildImagePrompt(question string) string {
	if question == "" {
		return imageExtractionPrompt
	}
	return "You are answering a question about an image for a text-only coding agent that cannot see it. " +
		"Answer using only what is visible in the image. Transcribe relevant text or code verbatim, " +
		"and state uncertainty instead of guessing.\n\nQuestion: " + question
}

type imageCacheEntry struct {
	Path          string    `json:"path"`
	FileSHA256    string    `json:"file_sha256"`
	Model         string    `json:"model"`
	PromptVersion string    `json:"prompt_version"`
	Question      string    `json:"question,omitempty"`
	Extraction    string    `json:"extraction"`
	CreatedAt     time.Time `json:"created_at"`
}

// inspectCacheKey hashes every input that can change the extraction. Length
// prefixes keep ambiguous concatenations from colliding.
func inspectCacheKey(fileSHA, model, version, question string) string {
	h := sha256.New()
	for _, part := range []string{fileSHA, model, version, question} {
		fmt.Fprintf(h, "%d:%s\n", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func readImageCache(dir, key, fileSHA, model, question string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, key+".json"))
	if err != nil {
		return "", false
	}
	var e imageCacheEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return "", false
	}
	if strings.TrimSpace(e.Extraction) == "" ||
		e.FileSHA256 != fileSHA || e.Model != model ||
		e.PromptVersion != inspectImagePromptVersion || e.Question != question {
		return "", false
	}
	return e.Extraction, true
}

func writeImageCache(dir, key string, e imageCacheEntry) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	encoded, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return "", err
	}
	if err := writeFileAtomic(filepath.Join(dir, key+".json"), encoded); err != nil {
		return "", err
	}
	txtPath := filepath.Join(dir, key+".txt")
	if err := writeFileAtomic(txtPath, []byte(e.Extraction)); err != nil {
		return "", err
	}
	return txtPath, nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

type preparedImage struct {
	Data      []byte
	MediaType string
	Width     int
	Height    int
}

// prepareImage validates the bytes and keeps the payload within vision-API
// limits. Small images pass through untouched; oversized or large ones are
// downscaled and re-encoded as JPEG (composited on white for transparency).
func prepareImage(data []byte, mediaType string) (preparedImage, error) {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return preparedImage{}, fmt.Errorf("decode image: %v", err)
		}
		if cfg.Width <= inspectImageMaxDimension && cfg.Height <= inspectImageMaxDimension && len(data) <= inspectImageMaxPayload {
			return preparedImage{Data: data, MediaType: mediaType, Width: cfg.Width, Height: cfg.Height}, nil
		}
		src, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return preparedImage{}, fmt.Errorf("decode image: %v", err)
		}
		dw, dh := fitDimensions(cfg.Width, cfg.Height, inspectImageMaxDimension)
		resized := resizeOverWhite(src, dw, dh)
		for _, quality := range []int{88, 78, 65} {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: quality}); err != nil {
				return preparedImage{}, fmt.Errorf("re-encode image: %v", err)
			}
			if buf.Len() <= inspectImageMaxPayload {
				return preparedImage{Data: buf.Bytes(), MediaType: "image/jpeg", Width: dw, Height: dh}, nil
			}
		}
		return preparedImage{}, fmt.Errorf("image is still over %d bytes after downscaling", inspectImageMaxPayload)
	case "image/webp":
		// WebP passes through untouched (vision APIs accept it), but we can't
		// downscale it with the standard library.
		if len(data) > inspectImageMaxPayload {
			return preparedImage{}, fmt.Errorf("webp image is %d bytes, over the %d byte limit; convert it to PNG or JPEG", len(data), inspectImageMaxPayload)
		}
		return preparedImage{Data: data, MediaType: mediaType}, nil
	default:
		return preparedImage{}, fmt.Errorf("not a supported image (%s); read text files with read_file instead", mediaType)
	}
}

func fitDimensions(w, h, maxDim int) (int, int) {
	if w <= maxDim && h <= maxDim {
		return w, h
	}
	if w >= h {
		nh := h * maxDim / w
		if nh < 1 {
			nh = 1
		}
		return maxDim, nh
	}
	nw := w * maxDim / h
	if nw < 1 {
		nw = 1
	}
	return nw, maxDim
}

// resizeOverWhite performs a bilinear resample and composites onto white so
// transparent PNGs don't turn black when JPEG-encoded.
func resizeOverWhite(src image.Image, dw, dh int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	if sw == 0 || sh == 0 || dw == 0 || dh == 0 {
		return dst
	}
	for y := 0; y < dh; y++ {
		fy := (float64(y)+0.5)*float64(sh)/float64(dh) - 0.5
		if fy < 0 {
			fy = 0
		}
		if fy > float64(sh-1) {
			fy = float64(sh - 1)
		}
		y0 := int(fy)
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		wy := fy - float64(y0)
		for x := 0; x < dw; x++ {
			fx := (float64(x)+0.5)*float64(sw)/float64(dw) - 0.5
			if fx < 0 {
				fx = 0
			}
			if fx > float64(sw-1) {
				fx = float64(sw - 1)
			}
			x0 := int(fx)
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			wx := fx - float64(x0)

			r00, g00, b00, a00 := src.At(b.Min.X+x0, b.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(b.Min.X+x1, b.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(b.Min.X+x0, b.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(b.Min.X+x1, b.Min.Y+y1).RGBA()

			w00 := (1 - wx) * (1 - wy)
			w10 := wx * (1 - wy)
			w01 := (1 - wx) * wy
			w11 := wx * wy
			r := float64(r00)*w00 + float64(r10)*w10 + float64(r01)*w01 + float64(r11)*w11
			g := float64(g00)*w00 + float64(g10)*w10 + float64(g01)*w01 + float64(g11)*w11
			bl := float64(b00)*w00 + float64(b10)*w10 + float64(b01)*w01 + float64(b11)*w11
			a := float64(a00)*w00 + float64(a10)*w10 + float64(a01)*w01 + float64(a11)*w11

			// Premultiplied source over opaque white.
			r += 65535 - a
			g += 65535 - a
			bl += 65535 - a
			dst.SetRGBA(x, y, color.RGBA{
				R: clampByte(r),
				G: clampByte(g),
				B: clampByte(bl),
				A: 255,
			})
		}
	}
	return dst
}

func clampByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 65535 {
		return 255
	}
	return uint8(v / 257)
}

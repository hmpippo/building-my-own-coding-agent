// Package provider defines the LLM-backend interface and houses each
// concrete implementation. The harness only talks to providers through
// the Provider interface — swap implementations to swap models or SDKs.
package provider

import (
	"context"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

type Provider interface {
	Send(ctx context.Context, messages []api.Message, tools []api.ToolDef) (api.Response, error)
	Model() string
	SetModel(name string)
}

// StreamingProvider is the optional streaming half of a Provider. Stream
// calls onText with raw assistant-text deltas as they arrive and still returns
// the complete Response at the end (with the same Blocks, Usage, and
// StopReason that Send would have produced). Contract: concatenating every
// onText delta must equal the concatenation of text blocks in the returned
// Response, in order. onText may be nil, which means "stream silently" — no
// other behavior changes.
//
// It is a separate interface so callers that don't care about streaming
// (compaction, tests, simple providers) keep using Send, and a provider that
// cannot stream simply doesn't implement it.
type StreamingProvider interface {
	Stream(ctx context.Context, messages []api.Message, tools []api.ToolDef, onText func(delta string)) (api.Response, error)
}

// ModelInfo is one entry from a provider's /models endpoint. Loaded is
// optional (mlx_vlm.server reports which model is resident in memory).
type ModelInfo struct {
	ID     string
	Loaded bool
}

// ModelLister is the optional half of a Provider that can enumerate the
// models its backend serves. Like StreamingProvider it is separate so
// providers without a model list don't have to fake one.
type ModelLister interface {
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// ImageInput is one image passed to a vision-capable backend. Images live
// only inside these one-shot calls — they never enter api.Message, history,
// sessions, or compaction.
type ImageInput struct {
	Data      []byte
	MediaType string
}

// ImageDescriber is the optional half of a Provider that can inspect an
// image with a single self-contained prompt. The inspect_image tool uses it
// to turn pixels into cached text that the main model can read on any turn.
type ImageDescriber interface {
	DescribeImage(ctx context.Context, img ImageInput, prompt string) (string, error)
	// VisionModel identifies the model for the extraction cache key, so
	// switching vision backends re-extracts instead of serving stale text.
	VisionModel() string
}

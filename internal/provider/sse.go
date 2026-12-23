package provider

import (
	"bufio"
	"bytes"
	"io"

	"github.com/openai/openai-go/packages/ssestream"
)

// The SDK's default SSE decoder dispatches an event for every blank line,
// even when the block contained only comments (e.g. mlx_lm.server's
// ": keepalive 512/1024" while it processes a long prompt). The resulting
// event has empty Data, and Stream.Next's json.Unmarshal fails with
// "unexpected end of JSON input". Per the SSE spec a block with no data
// lines must not dispatch, so register a decoder that follows that rule.
//
// Registration is keyed by the exact Content-Type header, so cover the forms
// OpenAI-compatible servers send.
func init() {
	for _, contentType := range []string{
		"text/event-stream",
		"text/event-stream; charset=utf-8",
		"text/event-stream;charset=utf-8",
	} {
		ssestream.RegisterDecoder(contentType, newSSEDecoder)
	}
}

type sseDecoder struct {
	rc  io.ReadCloser
	scn *bufio.Scanner
	evt ssestream.Event
	err error
}

func newSSEDecoder(rc io.ReadCloser) ssestream.Decoder {
	scn := bufio.NewScanner(rc)
	scn.Buffer(nil, bufio.MaxScanTokenSize<<9)
	return &sseDecoder{rc: rc, scn: scn}
}

func (d *sseDecoder) Next() bool {
	if d.err != nil {
		return false
	}
	var (
		event   string
		data    bytes.Buffer
		hasData bool
	)
	for d.scn.Scan() {
		line := d.scn.Bytes()
		if len(line) == 0 {
			// End of an SSE block. Comment-only blocks (keepalives)
			// leave hasData false and must not be dispatched.
			if !hasData || data.Len() == 0 {
				event = ""
				data.Reset()
				hasData = false
				continue
			}
			d.evt = ssestream.Event{Type: event, Data: data.Bytes()}
			return true
		}
		if line[0] == ':' {
			continue // comment line
		}
		name, value, _ := bytes.Cut(line, []byte(":"))
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}
		switch string(name) {
		case "event":
			event = string(value)
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			data.Write(value)
			hasData = true
		}
	}
	if err := d.scn.Err(); err != nil {
		d.err = err
	}
	return false
}

func (d *sseDecoder) Event() ssestream.Event { return d.evt }
func (d *sseDecoder) Err() error             { return d.err }
func (d *sseDecoder) Close() error           { return d.rc.Close() }

package ui

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// CopyToClipboard writes text to the system clipboard. It shells out to the
// platform's clipboard tool instead of pulling in a cgo dependency, and
// returns a readable error when none is installed so /copy can explain
// itself instead of failing silently.
func CopyToClipboard(text string) error {
	var candidates [][]string
	switch runtime.GOOS {
	case "darwin":
		candidates = [][]string{{"pbcopy"}}
	case "windows":
		candidates = [][]string{{"clip"}}
	default:
		// Wayland first, then the two X11 classics. Order matters only when
		// several are installed; all write to the same selection.
		candidates = [][]string{
			{"wl-copy"},
			{"xclip", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--input"},
		}
	}

	var lastErr error
	for _, argv := range candidates {
		path, err := exec.LookPath(argv[0])
		if err != nil {
			continue
		}
		cmd := exec.Command(path, argv[1:]...)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err != nil {
			lastErr = fmt.Errorf("%s: %w", argv[0], err)
			continue
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("no clipboard tool found (install pbcopy, wl-copy, xclip, or xsel)")
}

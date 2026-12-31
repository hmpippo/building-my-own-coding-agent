// Package mention implements @-path references for the chat input: finding
// the token under the cursor, building a browsable index of the working
// tree, filtering it as the user types, and expanding references into a
// marker block on submit.
//
// References are markers only — file contents are never inlined. The model
// is expected to read referenced paths with its own tools.
package mention

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// maxIndexEntries bounds a single walk so pointing the picker at a huge
// tree stays fast and memory-flat. The picker is a convenience, not a
// validation gate: any path can still be typed and submitted directly.
const maxIndexEntries = 10000

// skippedDirs prunes noisy directories from the picker index only. Explicit
// paths under them still work through Candidates' stat escape hatch and
// always work when typed by hand.
var skippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".next":        true,
	"target":       true,
}

// Entry is one browsable path relative to the index root.
type Entry struct {
	Path  string // slash-separated, relative to root
	IsDir bool
}

// Index is a snapshot of the working tree for the picker. Entries are
// filtered in memory on every keystroke; the disk is only touched when the
// index is built and for the explicit-path escape hatch.
type Index struct {
	root    string
	entries []Entry
}

// Build walks root and returns an Index. Hidden entries are skipped unless
// includeHidden is set; skipped dirs are always pruned.
func Build(root string, includeHidden bool) *Index {
	idx := &Index{root: root}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// Unreadable subtrees shouldn't abort the whole index.
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if skippedDirs[name] || (!includeHidden && strings.HasPrefix(name, ".")) {
				return fs.SkipDir
			}
		} else if !includeHidden && strings.HasPrefix(name, ".") {
			return nil
		}
		idx.entries = append(idx.entries, Entry{
			Path:  filepath.ToSlash(rel),
			IsDir: d.IsDir(),
		})
		if len(idx.entries) >= maxIndexEntries {
			return fs.SkipAll
		}
		return nil
	})
	return idx
}

// TokenAt inspects the whitespace-delimited token ending at the cursor and
// reports whether it is an @-mention. cursor is a rune offset into text;
// start is the rune offset of the '@'. Only an '@' at the start of the
// input or after whitespace triggers, so emails and mid-word '@' don't.
func TokenAt(text string, cursor int) (start int, query string, ok bool) {
	runes := []rune(text)
	if cursor < 0 || cursor > len(runes) {
		return 0, "", false
	}
	i := cursor
	for i > 0 && !unicode.IsSpace(runes[i-1]) {
		i--
	}
	if i >= cursor || runes[i] != '@' {
		return 0, "", false
	}
	if i > 0 && !unicode.IsSpace(runes[i-1]) {
		return 0, "", false
	}
	return i, string(runes[i+1 : cursor]), true
}

// Parse extracts @path tokens from submitted text, in order, without the
// leading '@'. Tokens are whitespace-delimited and must start with '@'.
func Parse(text string) []string {
	var refs []string
	for _, tok := range strings.Fields(text) {
		if len(tok) > 1 && tok[0] == '@' {
			refs = append(refs, tok[1:])
		}
	}
	return refs
}

// cleanQuery normalizes a typed query for matching and stat lookups.
func cleanQuery(q string) string {
	q = strings.TrimPrefix(q, "@")
	q = filepath.ToSlash(q)
	for strings.HasPrefix(q, "./") {
		q = q[2:]
	}
	q = strings.TrimPrefix(q, "/")
	return q
}

// Candidates returns up to limit entries matching query, best first.
// Empty query lists shallow entries first (like an unfolded root). If the
// query itself names an existing path, that entry is included even when it
// lives under a pruned dir like node_modules or is hidden.
func (idx *Index) Candidates(query string, limit int) []Entry {
	if limit <= 0 {
		return nil
	}
	q := cleanQuery(query)
	lowerQ := strings.ToLower(q)

	var out []Entry
	seen := map[string]bool{}
	if q != "" {
		if e, ok := idx.statEntry(q); ok {
			out = append(out, e)
			seen[e.Path] = true
		}
	}
	for _, e := range idx.entries {
		if seen[e.Path] || !matchPath(e.Path, lowerQ) {
			continue
		}
		out = append(out, e)
	}

	sortEntries(out, lowerQ)

	// stat-escape-hatch entries may duplicate nothing but can be outranked
	// weirdly by sorting; keep them only if they still match (they do).
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// statEntry is the explicit-path escape hatch: a typed path that exists on
// disk is always offered, even inside a pruned or hidden subtree.
func (idx *Index) statEntry(q string) (Entry, bool) {
	// A trailing slash is a drill-in query for the directory's children,
	// not a request to insert the directory itself.
	if strings.HasSuffix(q, "/") {
		return Entry{}, false
	}
	trimmed := q
	if trimmed == "" {
		return Entry{}, false
	}
	abs := filepath.Join(idx.root, filepath.FromSlash(trimmed))
	info, err := os.Stat(abs)
	if err != nil {
		return Entry{}, false
	}
	return Entry{Path: trimmed, IsDir: info.IsDir()}, true
}

// matchPath reports whether query segments appear in order as prefixes of
// path segments: "ui/pro" matches "internal/ui/program.go", "deb" matches
// "internal/debug/debug.go". An empty query matches everything.
func matchPath(p, lowerQ string) bool {
	if lowerQ == "" {
		return true
	}
	// A trailing slash means "everything under this directory", which is
	// how the picker drills into an accepted directory.
	if strings.HasSuffix(lowerQ, "/") {
		return strings.HasPrefix(strings.ToLower(p), lowerQ)
	}
	var qseg []string
	for _, s := range strings.Split(lowerQ, "/") {
		if s != "" {
			qseg = append(qseg, s)
		}
	}
	if len(qseg) == 0 {
		return true
	}
	qi := 0
	for _, pseg := range strings.Split(strings.ToLower(p), "/") {
		if qi < len(qseg) && strings.HasPrefix(pseg, qseg[qi]) {
			qi++
		}
	}
	return qi == len(qseg)
}

func sortEntries(entries []Entry, lowerQ string) {
	qbase := lowerQ
	if i := strings.LastIndexByte(qbase, '/'); i >= 0 {
		qbase = qbase[i+1:]
	}
	baseOf := func(p string) string {
		if i := strings.LastIndexByte(p, '/'); i >= 0 {
			return strings.ToLower(p[i+1:])
		}
		return strings.ToLower(p)
	}
	rank := func(e Entry) int {
		if lowerQ == "" {
			return 0
		}
		base := baseOf(e.Path)
		switch {
		case base == qbase:
			return 0
		case strings.HasPrefix(base, qbase):
			return 1
		default:
			return 2
		}
	}
	depth := func(p string) int { return strings.Count(p, "/") }
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra < rb
		}
		if da, db := depth(a.Path), depth(b.Path); da != db {
			return da < db
		}
		if a.IsDir != b.IsDir {
			return a.IsDir
		}
		return a.Path < b.Path
	})
}

// Expand prepends a compact marker block to text for the given references.
// Paths are annotated by os.Stat so the model knows whether to read a file
// or list a directory. Non-existent paths pass through unannotated. baseDir
// is the directory relative refs resolve against.
func Expand(text string, refs []string, baseDir string) string {
	if len(refs) == 0 {
		return text
	}
	var lines []string
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		display := filepath.ToSlash(ref)
		trimmed := strings.TrimSuffix(display, "/")
		abs := filepath.Join(baseDir, filepath.FromSlash(trimmed))
		info, err := os.Stat(abs)
		switch {
		case err == nil && info.IsDir():
			if !strings.HasSuffix(display, "/") {
				display += "/"
			}
			lines = append(lines, "- "+display+" (directory; list with the bash tool if needed)")
		case err == nil:
			lines = append(lines, "- "+display+" (file)")
		default:
			lines = append(lines, "- "+display)
		}
	}
	if len(lines) == 0 {
		return text
	}
	return "Referenced paths:\n" + strings.Join(lines, "\n") + "\n\n" + text
}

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
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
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

// mentionToken is one whitespace-delimited token, with rune offsets into
// the original text. Double-quoted spans and backslash escapes keep spaces
// inside a token so @"Screenshot 2026.png" parses as one reference.
type mentionToken struct {
	start, end int
	raw        string
}

func scanMentionTokens(runes []rune) []mentionToken {
	var out []mentionToken
	i := 0
	for i < len(runes) {
		for i < len(runes) && unicode.IsSpace(runes[i]) {
			i++
		}
		if i >= len(runes) {
			break
		}
		start := i
		inQuote := false
		for i < len(runes) {
			r := runes[i]
			if r == '\\' && i+1 < len(runes) {
				i += 2
				continue
			}
			if r == '"' {
				inQuote = !inQuote
				i++
				continue
			}
			if !inQuote && unicode.IsSpace(r) {
				break
			}
			i++
		}
		out = append(out, mentionToken{start: start, end: i, raw: string(runes[start:i])})
	}
	return out
}

// unquoteMention strips double quotes and resolves backslash escapes for
// quotes, backslashes, and whitespace. Other backslashes (Windows paths) are
// left intact.
func unquoteMention(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == '\\' && i+size < len(s) {
			next, nsize := utf8.DecodeRuneInString(s[i+size:])
			if next == '"' || next == '\\' || unicode.IsSpace(next) {
				b.WriteRune(next)
				i += size + nsize
				continue
			}
		}
		if r == '"' {
			i += size
			continue
		}
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

// TokenAt inspects the token containing the cursor and reports whether it
// is an @-mention. cursor is a rune offset into text; start is the rune
// offset of the '@'; query is the text typed after the '@' up to the cursor,
// with any quoting removed. Only an '@' at the start of a token triggers, so
// emails and mid-word '@' don't.
func TokenAt(text string, cursor int) (start int, query string, ok bool) {
	runes := []rune(text)
	if cursor < 0 || cursor > len(runes) {
		return 0, "", false
	}
	for _, tok := range scanMentionTokens(runes) {
		if tok.start >= cursor {
			break
		}
		if cursor > tok.end {
			continue
		}
		if tok.raw[0] != '@' {
			return 0, "", false
		}
		prefix := string(runes[tok.start:cursor])
		return tok.start, unquoteMention(prefix[1:]), true
	}
	return 0, "", false
}

// CleanRef turns a path reference as it may appear in a tool call or a
// mention token into a plain filesystem path: whitespace trimmed, a leading
// '@' removed, and quotes/escapes resolved. Tools use it so a model copying
// an @-mention argument verbatim still resolves the intended file.
func CleanRef(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "@")
	return unquoteMention(s)
}

// Parse extracts @path tokens from submitted text, in order, without the
// leading '@' or surrounding quotes. Tokens must start with '@'.
func Parse(text string) []string {
	var refs []string
	for _, tok := range scanMentionTokens([]rune(text)) {
		if len(tok.raw) > 1 && tok.raw[0] == '@' {
			if ref := unquoteMention(tok.raw[1:]); ref != "" {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

// FormatRef turns a path into an @-mention token, quoting it when the path
// contains whitespace or a double quote so it survives Parse.
func FormatRef(path string) string {
	if strings.IndexFunc(path, unicode.IsSpace) >= 0 || strings.Contains(path, `"`) {
		escaped := strings.ReplaceAll(path, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		return `@"` + escaped + `"`
	}
	return "@" + path
}

// IsImagePath reports whether the extension looks like an image. It is only
// a hint for annotations and paste handling; inspect_image verifies the
// actual bytes.
func IsImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// NormalizePastedImagePaths rewrites a paste that consists entirely of
// existing image paths into @-mention tokens. Terminals deliver drag-and-drop
// as pasted text, varying between raw paths, quoted paths, backslash-escaped
// spaces, and file:// URIs. If anything in the paste is not an existing image
// file, the paste is left alone so pasted code or prose is never rewritten.
func NormalizePastedImagePaths(pasted, baseDir string) (string, bool) {
	trimmed := strings.TrimSpace(pasted)
	if trimmed == "" {
		return "", false
	}
	// Most drops are a single path, possibly with unescaped spaces.
	if ref, ok := pastedImageRef(trimmed, baseDir); ok {
		return ref + " ", true
	}
	words := splitPathWords(trimmed)
	if len(words) == 0 {
		return "", false
	}
	refs := make([]string, 0, len(words))
	for _, w := range words {
		ref, ok := pastedImageRef(w, baseDir)
		if !ok {
			return "", false
		}
		refs = append(refs, ref)
	}
	return strings.Join(refs, " ") + " ", true
}

func pastedImageRef(raw, baseDir string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "@")
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		s = s[1 : len(s)-1]
	}
	s = unquoteMention(s)
	if strings.HasPrefix(s, "file://") {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "file" {
			return "", false
		}
		s = u.Path
	}
	if strings.HasPrefix(s, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			s = filepath.Join(home, s[2:])
		}
	}
	if s == "" || !IsImagePath(s) {
		return "", false
	}
	disk := filepath.FromSlash(s)
	if !filepath.IsAbs(disk) {
		disk = filepath.Join(baseDir, disk)
	}
	info, err := os.Stat(disk)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return FormatRef(filepath.ToSlash(s)), true
}

// splitPathWords splits shell-style quoted/escaped path lists (as terminals
// paste on multi-file drag-and-drop) into unquoted words.
func splitPathWords(s string) []string {
	var (
		words              []string
		b                  strings.Builder
		inSingle, inDouble bool
		escaped, has       bool
	)
	flush := func() {
		if has {
			words = append(words, b.String())
			b.Reset()
			has = false
		}
	}
	for _, r := range s {
		if escaped {
			b.WriteRune(r)
			has = true
			escaped = false
			continue
		}
		switch {
		case r == '\\' && !inSingle:
			escaped, has = true, true
		case r == '"' && !inSingle:
			inDouble, has = !inDouble, true
		case r == '\'' && !inDouble:
			inSingle, has = !inSingle, true
		case !inSingle && !inDouble && unicode.IsSpace(r):
			flush()
		default:
			b.WriteRune(r)
			has = true
		}
	}
	flush()
	return words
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
		abs := filepath.FromSlash(trimmed)
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(baseDir, abs)
		}
		info, err := os.Stat(abs)
		switch {
		case err == nil && info.IsDir():
			if !strings.HasSuffix(display, "/") {
				display += "/"
			}
			lines = append(lines, "- "+display+" (directory; list with the bash tool if needed)")
		case err == nil && IsImagePath(trimmed):
			lines = append(lines, "- "+display+` (image; call inspect_image with path "`+display+`")`)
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

// Package skill loads Agent Skills (https://agentskills.io): a directory with a
// SKILL.md holding YAML frontmatter (name, description) plus markdown
// instructions. Skills use progressive disclosure: only the catalog (name +
// description) goes into the system prompt; the body is fetched on demand by
// the load_skill tool, and bundled files are reached through the existing
// read_file/bash tools.
//
// The spec deliberately does not mandate where skill directories live. We scan
// the emerging cross-client convention (.agents/skills) plus Claude Code's
// location (.claude/skills), at both project and user scope.
package skill

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	// maxIndexDescriptionRunes caps each description in the catalog. Every byte
	// here is paid for on every request, same tradeoff as AGENTS.md.
	maxIndexDescriptionRunes = 300
	// maxIndexSkills caps how many skills are listed in the system prompt. The
	// rest stay loadable by name and visible in /skills.
	maxIndexSkills = 50
)

// Skill is one loaded SKILL.md.
type Skill struct {
	Name        string // frontmatter name; falls back to the directory name
	Description string // when-to-use trigger shown in the catalog
	Body        string // markdown after the frontmatter
	Dir         string // absolute skill directory, for bundled files
	Source      string // absolute path to SKILL.md
}

// Registry holds the loaded skills by name. First loaded wins on collisions.
type Registry struct {
	skills map[string]Skill
	roots  []string
}

func NewRegistry() *Registry {
	return &Registry{skills: map[string]Skill{}}
}

// Default is the package-level registry. main loads it at startup; tools read
// it lazily so tests and headless callers can swap it out.
var Default = NewRegistry()

// DefaultRoots returns the directories scanned for skills in precedence order:
// project before user, cross-client .agents before Claude Code's .claude.
// Nonexistent roots are skipped silently by Load.
func DefaultRoots(cwd, home string) []string {
	var roots []string
	if cwd != "" {
		roots = append(roots,
			filepath.Join(cwd, ".agents", "skills"),
			filepath.Join(cwd, ".claude", "skills"),
		)
	}
	if home != "" {
		roots = append(roots,
			filepath.Join(home, ".agents", "skills"),
			filepath.Join(home, ".claude", "skills"),
		)
	}
	return roots
}

// Load scans each root (in order) for <root>/<name>/SKILL.md. Non-fatal
// problems — missing descriptions, malformed frontmatter, name mismatches,
// shadowed duplicates — are returned as human-readable warnings; Load only
// fails if nothing could be scanned at all. Missing roots are silent.
func Load(roots ...string) (*Registry, []string) {
	reg := NewRegistry()
	reg.roots = append([]string(nil), roots...)
	var warnings []string

	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			if !os.IsNotExist(err) {
				warnings = append(warnings, fmt.Sprintf("cannot read %s: %v", root, err))
			}
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			dir := filepath.Join(root, name)
			// DirEntry.IsDir is false for symlinks; stat follows them so
			// symlinked skill folders (a common sharing trick) load too.
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() {
				continue
			}
			source := filepath.Join(dir, "SKILL.md")
			data, err := os.ReadFile(source)
			if err != nil {
				if !os.IsNotExist(err) {
					warnings = append(warnings, fmt.Sprintf("%s: %v", source, err))
				}
				continue
			}
			s, warns, err := parseSkill(string(data), dir, name)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s: %v (skipped)", source, err))
				continue
			}
			warnings = append(warnings, warns...)
			absDir, err := filepath.Abs(dir)
			if err != nil {
				absDir = dir
			}
			absSource, err := filepath.Abs(source)
			if err != nil {
				absSource = source
			}
			s.Dir, s.Source = absDir, absSource

			if prev, ok := reg.skills[s.Name]; ok {
				warnings = append(warnings,
					fmt.Sprintf("skill %q in %s is shadowed by %s", s.Name, s.Source, prev.Source))
				continue
			}
			reg.skills[s.Name] = s
		}
	}
	return reg, warnings
}

// parseSkill decodes the frontmatter and returns warnings for lenient fixes
// (missing name, name/directory mismatch). A missing description is fatal
// because the model has no way to discover the skill without it.
func parseSkill(content, dir, dirName string) (Skill, []string, error) {
	fmText, body, ok := splitFrontmatter(content)
	if !ok {
		return Skill{}, nil, fmt.Errorf("missing YAML frontmatter (expected a leading --- block)")
	}
	var fm struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(fmText), &fm); err != nil {
		return Skill{}, nil, fmt.Errorf("invalid frontmatter: %v", err)
	}
	description := collapseSpace(fm.Description)
	if description == "" {
		return Skill{}, nil, fmt.Errorf("frontmatter is missing a description")
	}

	var warnings []string
	name := strings.TrimSpace(fm.Name)
	if name == "" {
		name = dirName
		warnings = append(warnings,
			fmt.Sprintf("%s: frontmatter has no name; using directory name %q", filepath.Join(dir, "SKILL.md"), dirName))
	} else if name != dirName {
		warnings = append(warnings,
			fmt.Sprintf("%s: frontmatter name %q does not match directory %q", filepath.Join(dir, "SKILL.md"), name, dirName))
	}
	return Skill{
		Name:        name,
		Description: description,
		Body:        strings.TrimSpace(body),
		Dir:         dir,
	}, warnings, nil
}

// splitFrontmatter separates the leading YAML block from the markdown body.
// Accepts CRLF line endings and a BOM; the closing delimiter may be --- or ...
func splitFrontmatter(content string) (frontmatter, body string, ok bool) {
	content = strings.TrimPrefix(content, "\uFEFF")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return "", "", false
	}
	rest := content[len("---\n"):]
	offset := 0
	for {
		nl := strings.IndexByte(rest[offset:], '\n')
		var line string
		next := len(rest)
		if nl >= 0 {
			line = rest[offset : offset+nl]
			next = offset + nl + 1
		} else {
			line = rest[offset:]
		}
		if line == "---" || line == "..." {
			return rest[:offset], rest[next:], true
		}
		if nl < 0 {
			return "", "", false
		}
		offset = next
	}
}

// All returns every skill sorted by name so catalogs and listings are stable.
func (r *Registry) All() []Skill {
	if r == nil || len(r.skills) == 0 {
		return nil
	}
	names := make([]string, 0, len(r.skills))
	for n := range r.skills {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Skill, 0, len(names))
	for _, n := range names {
		out = append(out, r.skills[n])
	}
	return out
}

// Get looks up a skill by name. Names are matched exactly to the key the
// catalog printed, so no path handling happens on user-controlled input.
func (r *Registry) Get(name string) (Skill, bool) {
	if r == nil {
		return Skill{}, false
	}
	s, ok := r.skills[name]
	return s, ok
}

// Roots returns the directories this registry scanned, in precedence order.
func (r *Registry) Roots() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.roots...)
}

// Index renders the catalog block appended to the system prompt. Empty string
// when no skills are installed, matching loadAgentsContext's style of adding
// nothing rather than an empty heading.
func (r *Registry) Index() string {
	all := r.All()
	if len(all) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n# Skills\n\n")
	b.WriteString("Skills are instruction packs loaded on demand. When a task matches a skill's description, call `load_skill` with its name before starting. ")
	b.WriteString("The result includes the skill's directory so bundled scripts and references can be opened with the normal tools.\n\n")

	limit := len(all)
	if limit > maxIndexSkills {
		limit = maxIndexSkills
	}
	for _, s := range all[:limit] {
		fmt.Fprintf(&b, "- `%s`: %s (%s)\n", s.Name, clipRunes(s.Description, maxIndexDescriptionRunes), s.Source)
	}
	if hidden := len(all) - limit; hidden > 0 {
		fmt.Fprintf(&b, "\n[%d more skills omitted from the catalog; /skills lists them all]\n", hidden)
	}
	return b.String()
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}

package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/skill"
)

const (
	// maxSkillBodyBytes keeps a pathological SKILL.md from flooding the
	// conversation. The agent loop would clamp at MaxToolResultBytes anyway;
	// capping here gives the model a clean footer instead of a raw cut.
	maxSkillBodyBytes = 48 << 10
	maxSkillFiles     = 20
)

// LoadSkillTool exposes the skill catalog's second tier: the model names a
// skill from the system prompt and gets its full instructions back, along with
// the skill's directory so relative references like scripts/foo.py resolve.
type LoadSkillTool struct {
	// Registry is injectable for tests; nil means the package default that
	// main populates at startup.
	Registry *skill.Registry
}

func init() { Default.Register(&LoadSkillTool{}) }

func (t *LoadSkillTool) registry() *skill.Registry {
	if t.Registry != nil {
		return t.Registry
	}
	return skill.Default
}

func (*LoadSkillTool) Definition() api.ToolDef {
	return api.ToolDef{
		Name: "load_skill",
		Description: "Load the full instructions for a skill listed in the system prompt's Skills catalog. " +
			"Call this when a task matches a skill's description, before doing the work. " +
			"Returns the SKILL.md instructions plus the skill's directory for bundled files.",
		InputSchema: map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Skill name exactly as listed in the Skills catalog.",
			},
		},
		Required: []string{"name"},
	}
}

func (t *LoadSkillTool) Execute(_ context.Context, rawInput string) (string, bool) {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return fmt.Sprintf("invalid tool input: %v", err), true
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return "load_skill: `name` is required", true
	}

	reg := t.registry()
	s, ok := reg.Get(name)
	if !ok {
		all := reg.All()
		if len(all) == 0 {
			return "no skills are installed (looked in " +
				strings.Join(reg.Roots(), ", ") + ")", true
		}
		names := make([]string, len(all))
		for i, s := range all {
			names[i] = s.Name
		}
		return fmt.Sprintf("unknown skill %q; available skills: %s", name, strings.Join(names, ", ")), true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Directory: %s\n", s.Dir)
	if files := listSkillFiles(s.Dir); files != "" {
		fmt.Fprintf(&b, "Bundled files: %s\n", files)
	}
	b.WriteString("\n")
	body := s.Body
	if len(body) > maxSkillBodyBytes {
		cut := maxSkillBodyBytes
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = body[:cut] + fmt.Sprintf("\n\n[skill body truncated at %d KiB; read %s directly for the rest]", maxSkillBodyBytes>>10, s.Source)
	}
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
	}
	return b.String(), false
}

// listSkillFiles names the immediate children of the skill directory (minus
// SKILL.md) so the model knows what supporting material exists without
// exploring first. Directories get a trailing slash.
func listSkillFiles(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if n == "SKILL.md" || strings.HasPrefix(n, ".") {
			continue
		}
		if e.IsDir() {
			n += "/"
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return ""
	}
	if len(names) > maxSkillFiles {
		rest := len(names) - maxSkillFiles
		names = append(names[:maxSkillFiles], fmt.Sprintf("+%d more", rest))
	}
	return strings.Join(names, ", ")
}

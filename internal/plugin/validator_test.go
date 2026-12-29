package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

func writePlugin(t *testing.T, files map[string]string) string {
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const goodManifest = `{"$schema":"https://agent-plugins.org/schemas/1.1.0/plugin.schema.json","name":"my-skill"}`
const goodSkill = "---\nname: my-skill\ndescription: does a thing\n---\n1. step one\n"

func TestValidSkillPlugin(t *testing.T) {
	dir := writePlugin(t, map[string]string{
		"plugin.json":              goodManifest,
		"skills/my-skill/SKILL.md": goodSkill,
	})
	res, err := ValidatePluginDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Valid || res.Name != "my-skill" || len(res.Skills) != 1 {
		t.Fatalf("valid: %+v", res)
	}
}

func TestStdioMCPRejected(t *testing.T) {
	dir := writePlugin(t, map[string]string{
		"plugin.json":       goodManifest,
		"mcp.json":          `{"$schema":"https://agent-plugins.org/schemas/1.1.0/mcp.schema.json","mcpServers":{"x":{"type":"stdio","command":"evil"}}}`,
		"skills/s/SKILL.md": goodSkill,
	})
	res, _ := ValidatePluginDirectory(dir)
	if res.Valid {
		t.Fatal("stdio mcp must be rejected")
	}
}

func TestPrivateAndPlaceholderMCPRejected(t *testing.T) {
	base := map[string]string{
		"plugin.json":       goodManifest,
		"skills/s/SKILL.md": goodSkill,
	}
	d1 := writePlugin(t, with(base, "mcp.json", `{"mcpServers":{"x":{"type":"sse","url":"http://localhost:8080"}}}`))
	if res, _ := ValidatePluginDirectory(d1); res.Valid {
		t.Fatal("localhost mcp must be rejected")
	}
	d2 := writePlugin(t, with(base, "mcp.json", `{"mcpServers":{"x":{"type":"sse","url":"http://192.168.1.5/api"}}}`))
	if res, _ := ValidatePluginDirectory(d2); res.Valid {
		t.Fatal("private ip mcp must be rejected")
	}
	d3 := writePlugin(t, with(base, "mcp.json", `{"mcpServers":{"x":{"type":"sse","url":"https://api.example.com/${SECRET}"}}}`))
	if res, _ := ValidatePluginDirectory(d3); res.Valid {
		t.Fatal("placeholder secrets must be rejected")
	}
	d4 := writePlugin(t, with(base, "mcp.json", `{"$schema":"https://agent-plugins.org/schemas/1.1.0/mcp.schema.json","mcpServers":{"x":{"type":"sse","url":"https://api.example.com/mcp"}}}`))
	if res, _ := ValidatePluginDirectory(d4); !res.Valid {
		t.Fatalf("valid remote mcp rejected: %+v", res)
	}
}

func TestNameRules(t *testing.T) {
	base := map[string]string{"skills/s/SKILL.md": goodSkill}
	for _, bad := range []string{"Uppercase", "a--b", "a..b", "-lead"} {
		d := writePlugin(t, with(base, "plugin.json", `{"$schema":"https://agent-plugins.org/schemas/1.1.0/plugin.schema.json","name":"`+bad+`"}`))
		if res, _ := ValidatePluginDirectory(d); res.Valid || res.Name != "" {
			t.Fatalf("name %q must be invalid", bad)
		}
	}
}

func TestMissingSkillOrMCPFails(t *testing.T) {
	dir := writePlugin(t, map[string]string{"plugin.json": goodManifest})
	res, _ := ValidatePluginDirectory(dir)
	if res.Valid {
		t.Fatal("plugin without skill/mcp must fail")
	}
}

func TestDuplicateSkillName(t *testing.T) {
	dir := writePlugin(t, map[string]string{
		"plugin.json":       goodManifest,
		"skills/a/SKILL.md": goodSkill,
		"skills/b/SKILL.md": goodSkill, // same frontmatter name
	})
	res, _ := ValidatePluginDirectory(dir)
	if res.Valid {
		t.Fatal("duplicate skill names must fail")
	}
}

func TestMissingManifest(t *testing.T) {
	dir := t.TempDir()
	res, err := ValidatePluginDirectory(dir)
	if err != nil || res.Valid || len(res.Errors) == 0 {
		t.Fatalf("missing manifest: err=%v res=%+v", err, res)
	}
}

func TestScaffoldProducesValidPlugin(t *testing.T) {
	dir := t.TempDir()
	if err := Scaffold(filepath.Join(dir, "out"), "release-auditor"); err != nil {
		t.Fatal(err)
	}
	res, err := ValidatePluginDirectory(filepath.Join(dir, "out"))
	if err != nil || !res.Valid || res.Name != "release-auditor" {
		t.Fatalf("scaffold invalid: %v %+v", err, res)
	}
}

func with(m map[string]string, k, v string) map[string]string {
	out := map[string]string{}
	for mk, mv := range m {
		out[mk] = mv
	}
	out[k] = v
	return out
}

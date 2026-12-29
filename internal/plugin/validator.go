// Package plugin ports @mosen/plugin-kit validation rules (Apache-2.0):
// declarative-only plugins — plugin.json + optional mcp.json (remote HTTPS MCP,
// no stdio) + skills/*/SKILL.md with YAML frontmatter.
package plugin

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxComponentBytes = 100 << 10

var (
	pluginNameRe  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,62}[a-z0-9])?$`)
	placeholderRe = regexp.MustCompile(`\$\{[^}]+\}`)
)

// Result mirrors upstream PluginValidationResult.
type Result struct {
	PluginDir  string   `json:"pluginDir"`
	Valid      bool     `json:"valid"`
	Name       string   `json:"name,omitempty"`
	Skills     []string `json:"skills"`
	MCPServers []string `json:"mcpServers"`
	Errors     []string `json:"errors"`
}

func isPrivateOrLocalHost(host string) bool {
	h := strings.Trim(strings.ToLower(host), "[]")
	if h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".local") {
		return true
	}
	for _, p := range []string{"10.", "192.168.", "169.254."} {
		if strings.HasPrefix(h, p) {
			return true
		}
	}
	if m := regexp.MustCompile(`^172\.(\d{1,3})\.`).FindStringSubmatch(h); m != nil {
		oct := atoi(m[1])
		if oct >= 16 && oct <= 31 {
			return true
		}
	}
	return false
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// ValidatePluginDirectory mirrors upstream validatePluginDirectory.
func ValidatePluginDirectory(dir string) (*Result, error) {
	res := &Result{PluginDir: dir, Skills: []string{}, MCPServers: []string{}}
	addErr := func(msg string) { res.Errors = append(res.Errors, msg) }

	manifestPath := filepath.Join(dir, "plugin.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		addErr("missing required plugin.json manifest")
		return res, nil
	}
	if len(raw) > maxComponentBytes {
		addErr("plugin.json exceeds 100 KB limit")
	}
	var manifest struct {
		Schema string `json:"$schema"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		addErr("plugin.json is not valid JSON")
		return res, nil
	}
	version := ""
	if strings.Contains(manifest.Schema, "agent-plugins.org") {
		if strings.Contains(manifest.Schema, "/1.1.0/") {
			version = "1.1.0"
		} else {
			version = "1.0.0"
		}
	} else {
		addErr("plugin.json must declare a valid agent-plugins.org $schema URL")
	}
	if !pluginNameRe.MatchString(manifest.Name) || strings.Contains(manifest.Name, "--") || strings.Contains(manifest.Name, "..") {
		addErr("plugin.json 'name' must be 1-64 lowercase alphanumeric/dot/hyphen characters without '--' or '..'")
	} else {
		res.Name = manifest.Name
	}

	// optional mcp.json
	rawMCP, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if err == nil {
		if placeholderRe.Match(rawMCP) {
			addErr("mcp.json must not contain environment variable placeholders or secrets")
		}
		var mcp struct {
			Schema     string                     `json:"$schema"`
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if err := json.Unmarshal(rawMCP, &mcp); err != nil {
			addErr("mcp.json is not valid JSON")
		} else {
			if version == "1.1.0" && !strings.Contains(mcp.Schema, "/1.1.0/") {
				addErr("mcp.json $schema version must match plugin.json (1.1.0)")
			}
			if mcp.MCPServers == nil {
				addErr("mcp.json must contain an 'mcpServers' object")
			} else {
				for key, spec := range mcp.MCPServers {
					var entry struct {
						Type string `json:"type"`
						URL  string `json:"url"`
					}
					_ = json.Unmarshal(spec, &entry)
					if entry.Type != "streamable-http" && entry.Type != "sse" {
						addErr("mcpServers." + key + ".type must be \"streamable-http\" or \"sse\" (stdio is not permitted in catalog plugins)")
					}
					if entry.URL == "" {
						addErr("mcpServers." + key + ".url is required")
					} else {
						u, perr := urlParse(entry.URL)
						if perr != nil {
							addErr("mcpServers." + key + ".url is not a valid URL")
						} else {
							if u.Scheme != "https" {
								addErr("mcpServers." + key + ".url must use HTTPS")
							}
							if strings.Contains(entry.URL, "@") && strings.Contains(strings.Split(entry.URL, "//")[1], "@") {
								addErr("mcpServers." + key + ".url must not embed credentials")
							}
							if isPrivateOrLocalHost(u.Hostname()) {
								addErr("mcpServers." + key + ".url must be publicly reachable (no localhost or private IPs)")
							}
						}
					}
					res.MCPServers = append(res.MCPServers, key)
				}
			}
		}
	}

	// optional skills/
	skillsRoot := filepath.Join(dir, "skills")
	if ents, err := os.ReadDir(skillsRoot); err == nil {
		seen := map[string]bool{}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			skillFile := filepath.Join(skillsRoot, e.Name(), "SKILL.md")
			st, serr := os.Stat(skillFile)
			if serr != nil {
				addErr("skills/" + e.Name() + " is missing SKILL.md")
				continue
			}
			if st.Size() > maxComponentBytes {
				addErr("skills/" + e.Name() + "/SKILL.md exceeds 100 KB limit")
			}
			content, _ := os.ReadFile(skillFile)
			name, desc := parseFrontmatter(string(content))
			if name == "" || desc == "" {
				addErr("skills/" + e.Name() + "/SKILL.md requires YAML frontmatter with non-empty 'name' and 'description'")
				continue
			}
			if len(name) > 80 {
				addErr("skills/" + e.Name() + "/SKILL.md 'name' exceeds 80 characters")
			}
			if len(desc) > 2000 {
				addErr("skills/" + e.Name() + "/SKILL.md 'description' exceeds 2000 characters")
			}
			if seen[name] {
				addErr("duplicate skill name \"" + name + "\" inside plugin")
			}
			seen[name] = true
			res.Skills = append(res.Skills, name)
		}
	}

	if len(res.Skills) == 0 && len(res.MCPServers) == 0 {
		addErr("plugin must provide at least one skill (skills/*/SKILL.md) or remote MCP server")
	}
	res.Valid = len(res.Errors) == 0
	return res, nil
}

func urlParse(raw string) (*parsedURL, error) {
	// minimal URL parser avoiding net/url import cycle concerns
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd <= 0 {
		return nil, errors.New("bad url")
	}
	rest := raw[schemeEnd+3:]
	host := rest
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host = rest[:i]
	}
	if i := strings.IndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	return &parsedURL{Scheme: raw[:schemeEnd], Host: host}, nil
}

type parsedURL struct {
	Scheme string
	Host   string
}

func (u *parsedURL) Hostname() string {
	h := u.Host
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h, "]") {
		h = h[:i]
	}
	return h
}

// parseFrontmatter extracts name/description from `---\nkey: value\n---\n`.
func parseFrontmatter(md string) (name, desc string) {
	norm := strings.ReplaceAll(md, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return "", ""
	}
	closing := strings.Index(norm[4:], "\n---\n")
	if closing < 0 {
		return "", ""
	}
	block := norm[4 : 4+closing]
	for _, line := range strings.Split(block, "\n") {
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:i])
		val := strings.Trim(strings.TrimSpace(line[i+1:]), `"'`)
		switch key {
		case "name":
			name = val
		case "description":
			desc = val
		}
	}
	return name, desc
}

// Scaffold mirrors upstream scaffoldSkillPlugin.
func Scaffold(targetDir, pluginName string) error {
	if !pluginNameRe.MatchString(pluginName) {
		return errors.New("invalid plugin name")
	}
	skillDir := filepath.Join(targetDir, "skills", pluginName)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return err
	}
	manifest := map[string]string{
		"$schema":     "https://agent-plugins.org/schemas/1.1.0/plugin.schema.json",
		"name":        pluginName,
		"version":     "0.1.0",
		"description": "Custom lafaking skill playbook for " + pluginName + ".",
	}
	b, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(targetDir, "plugin.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	skill := "---\nname: " + pluginName + "\ndescription: Explain when your lafaking partner should activate " + pluginName + " and what outcome it produces.\n---\n1. Clarify the target scope and inputs before acting.\n2. Produce structured, verifiable deliverables rather than vague summaries.\n3. Request explicit approval before external writes or irreversible changes.\n"
	return os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skill), 0o644)
}

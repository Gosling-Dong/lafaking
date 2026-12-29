package sandbox

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// SecurityGuardRefusal is a port of @mosen/sandbox-kit sandboxSecurityGuardRefusal:
// returns a refusal category string, or "" when allowed.
func SecurityGuardRefusal(command string) string {
	c := strings.ToLower(command)
	for _, ip := range []string{"169.254.169.254", "metadata.google.internal", "100.100.100.200"} {
		if strings.Contains(c, ip) {
			return "cloud_metadata"
		}
	}
	if strings.Contains(c, "docker.sock") || strings.Contains(c, "containerd/containerd.sock") || strings.Contains(c, "/var/run/podman/podman.sock") {
		return "container_socket"
	}
	if strings.Contains(c, "/proc/1/") || regexp.MustCompile(`(^|\s)/proc/1(\s|$)`).MatchString(c) {
		return "kernel_sensitive_path"
	}
	escapeRe := regexp.MustCompile(`(^|[\s;|&])\b(nsenter|unshare|mount)\b`)
	if escapeRe.MatchString(c) {
		return "escape_primitive"
	}
	return ""
}

var catastrophicRules = []struct {
	re     *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`(?:^|\s|;|&&|\|\|)\s*rm\s+-[a-zA-Z]*r[a-zA-Z]*f?[a-zA-Z]*\s+(?:/|\*|--no-preserve-root)(?:\s|$)`), "blocked destructive root deletion command"},
	{regexp.MustCompile(`\b(?:mkfs(?:\.[a-z0-9]+)?|fdisk|diskutil\s+eraseDisk|dd\s+if=.*of=/dev/)\b`), "blocked raw disk formatting or block-device overwrite command"},
	{regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`), "blocked shell fork-bomb pattern"},
	{regexp.MustCompile(`\b(?:security\s+find-(?:generic|internet)-password|secret-tool\s+lookup)\b`), "blocked os keychain credential extraction command"},
}

// Verdict of a local command evaluation.
type Verdict struct {
	Allowed bool
	Reason  string
}

// EvaluateHostCommand is a port of packages/node-sdk guard.evaluateHostCommand:
// sandbox refusal -> catastrophic patterns -> protected credential tokens.
func EvaluateHostCommand(argv []string) Verdict {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return Verdict{false, "empty command argv"}
	}
	joined := strings.Join(argv, " ")
	if cat := SecurityGuardRefusal(joined); cat != "" {
		return Verdict{false, fmt.Sprintf("blocked by sandbox security boundary (%s)", cat)}
	}
	for _, r := range catastrophicRules {
		if r.re.MatchString(joined) {
			return Verdict{false, r.reason}
		}
	}
	for _, token := range argv {
		norm := strings.ToLower(strings.ReplaceAll(token, "\\", "/"))
		for seg := range map[string]bool{".ssh": true, ".gnupg": true, ".aws": true, ".kube": true, ".netrc": true, ".npmrc": true, ".docker": true, "keychains": true} {
			if norm == "~/"+seg || strings.HasPrefix(norm, "~/"+seg+"/") ||
				strings.Contains(norm, "/"+seg+"/") || strings.HasSuffix(norm, "/"+seg) {
				return Verdict{false, fmt.Sprintf("blocked direct command reference to protected credential store %q", seg)}
			}
		}
	}
	return Verdict{true, ""}
}

var errBlocked = errors.New("command blocked by security boundary")

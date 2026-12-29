// docker_test.go — DockerProvider 一致性验证（docker 守护进程可用时才跑）。
package sandbox

import (
	"strings"
	"testing"
)

func TestConformanceDocker(t *testing.T) {
	if !DockerAvailable() {
		t.Skip("docker daemon unavailable")
	}
	if err := RunConformanceSuite(NewDockerProvider("")); err != nil {
		t.Fatalf("docker conformance: %v", err)
	}
}

func TestDockerPathGuard(t *testing.T) {
	p := NewDockerProvider("")
	if d := p.Describe(); d.ID != "docker" || d.ContractVersion != "1" {
		t.Fatalf("descriptor = %+v", d)
	}
	for _, bad := range []string{"/etc/passwd", "/workspace/../../escape", "../sibling.txt"} {
		if _, err := resolvePath(bad); err == nil {
			t.Fatalf("resolvePath(%q) must fail", bad)
		}
	}
	for _, good := range []string{"notes/hello.txt", "/workspace/notes/hello.txt", "", "notes/../notes/a.txt"} {
		p, err := resolvePath(good)
		if err != nil {
			t.Fatalf("resolvePath(%q) unexpected err: %v", good, err)
		}
		if p != DockerWorkspace && !strings.HasPrefix(p, DockerWorkspace+"/") {
			t.Fatalf("resolvePath(%q) escaped workspace: %q", good, p)
		}
	}
}

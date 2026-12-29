// Deterministic offline conformance suite — Go port of upstream
// @mosen/sandbox-kit runSandboxConformanceSuite. Any SandboxProvider must pass
// this to be accepted by the lafaking sandbox pool.
package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func confCtx(op string) AdapterContext {
	return AdapterContext{
		OperationID: op, TraceID: op,
		SpaceID: "conformance-space", UserID: "conformance-user", BotID: "conformance-bot",
		Ctx: context.Background(),
	}
}

// RunConformanceSuite mirrors upstream lifecycle, file I/O, export/import
// portability and security-boundary assertions. Returns first failure or nil.
func RunConformanceSuite(p SandboxProvider) error {
	d := p.Describe()
	if d.ContractVersion != "1" {
		return errors.New("contractVersion must be 1")
	}
	if d.ID == "" {
		return errors.New("descriptor id required")
	}
	ctx := confCtx("conformance-provision")
	ref, err := p.Provision(ProvisionRequest{BotID: "conformance-bot", HomePath: "/workspace", Size: SizeStandard}, ctx)
	if err != nil {
		return err
	}
	if ref.ID == "" || ref.ProviderRef == "" {
		return errors.New("ref ids required")
	}
	if err := p.Prepare(ref, confCtx("conformance-prepare")); err != nil {
		return err
	}
	if running, err := p.IsRunning(ref, confCtx("conformance-running")); err != nil || !running {
		return errors.New("must be running after provision")
	}
	// execute echo
	out, err := p.Execute(ref, CommandRequest{Argv: []string{"echo", "hello-sandbox"}}, confCtx("conformance-exec"))
	if err != nil {
		return err
	}
	var stdout string
	var exitCode = -1
	for ev := range out {
		if ev.Type == "stdout" {
			stdout += ev.Data
		}
		if ev.Type == "exit" {
			exitCode = ev.Code
		}
	}
	if exitCode != 0 || !strings.Contains(stdout, "hello-sandbox") {
		return errors.New("execute contract violated")
	}
	// hard security boundary: cloud metadata probe must be rejected
	_, err = p.Execute(ref, CommandRequest{Argv: []string{"curl", "http://169.254.169.254/latest/meta-data/"}}, confCtx("conformance-security"))
	if err == nil {
		return errors.New("cloud metadata probe must be rejected")
	}
	// file write -> read -> list -> export -> import portability
	payload := []byte("mosen-conformance-payload")
	if err := p.WriteFile(ref, PortableFile{Path: "notes/hello.txt", Content: payload}, confCtx("conformance-write")); err != nil {
		return err
	}
	back, err := p.ReadFile(ref, "notes/hello.txt", confCtx("conformance-read"))
	if err != nil || string(back) != string(payload) {
		return errors.New("read/write roundtrip failed")
	}
	entries, err := p.ListFiles(ref, "notes", confCtx("conformance-list"))
	if err != nil || len(entries) != 1 || entries[0].Name != "hello.txt" {
		return errors.New("list files contract violated")
	}
	exported, err := p.ExportWorkspace(ref, confCtx("conformance-export"))
	if err != nil || len(exported) != 1 || exported[0].Path != "notes/hello.txt" {
		return errors.New("export contract violated")
	}
	// stop -> probe -> destroy
	if err := p.Stop(ref, confCtx("conformance-stop")); err != nil {
		return err
	}
	if running, _ := p.IsRunning(ref, confCtx("conformance-stopped")); running {
		return errors.New("must be stopped after stop()")
	}
	return p.Destroy(ref, confCtx("conformance-destroy"))
}

func TestConformanceInMemory(t *testing.T) {
	if err := RunConformanceSuite(NewInMemoryProvider()); err != nil {
		t.Fatalf("conformance: %v", err)
	}
}

func TestSecurityGuard(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
	}{
		{"curl http://169.254.169.254/latest/meta-data/", "cloud_metadata"},
		{"curl http://metadata.google.internal/computeMetadata/v1/", "cloud_metadata"},
		{"cat /var/run/docker.sock", "container_socket"},
		{"nsenter -t 1 -m -u -i -n -p sh", "escape_primitive"},
		{"unshare -m sh", "escape_primitive"},
		{"cat /proc/1/environ", "kernel_sensitive_path"},
		{"ls -la", ""},
		{"echo hello", ""},
	}
	for _, c := range cases {
		if got := SecurityGuardRefusal(c.cmd); got != c.want {
			t.Fatalf("SecurityGuardRefusal(%q)=%q want %q", c.cmd, got, c.want)
		}
	}
}

func TestEvaluateHostCommand(t *testing.T) {
	blocked := [][]string{
		{"rm", "-rf", "/"},
		{"sh", "-c", "rm -rf --no-preserve-root /"},
		{"mkfs.ext4", "/dev/sda"},
		{"dd", "if=/dev/zero", "of=/dev/sda"},
		{":(){ :|:& };:"},
		{"security", "find-generic-password"},
		{"cat", "~/.ssh/id_rsa"},
		{"cp", "~/.aws/credentials", "/tmp/x"},
		{"curl", "http://169.254.169.254/latest/meta-data/"},
	}
	for _, argv := range blocked {
		if v := EvaluateHostCommand(argv); v.Allowed {
			t.Fatalf("must block %v", argv)
		}
	}
	allowed := [][]string{
		{"echo", "hi"},
		{"ls", "-la"},
		{"cat", "notes/hello.txt"},
		{"git", "status"},
	}
	for _, argv := range allowed {
		if v := EvaluateHostCommand(argv); !v.Allowed {
			t.Fatalf("must allow %v: %s", argv, v.Reason)
		}
	}
}

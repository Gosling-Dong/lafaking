// docker.go — DockerProvider: 用 docker CLI 实现的 SandboxProvider（零 SDK 依赖）。
// 每 bot 一个容器（alpine 默认镜像），工作区固定 /workspace。
// 测试与 CI 在 docker 可用时跑 RunConformanceSuite；本机无 docker 时自动跳过。
package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"
)

const DockerWorkspace = "/workspace"

// DockerProvider provisions one container per sandbox.
type DockerProvider struct {
	Image string // 默认 alpine:3.19

	mu      sync.Mutex
	seq     int
	names   map[string]string // ref.ID -> container name
	stopped map[string]bool
}

func NewDockerProvider(image string) *DockerProvider {
	if image == "" {
		image = "alpine:3.19"
	}
	return &DockerProvider{Image: image, names: map[string]string{}, stopped: map[string]bool{}}
}

func (p *DockerProvider) Describe() AdapterDescriptor {
	return AdapterDescriptor{
		ID: "docker", ContractVersion: "1", AdapterVersion: "0.1.0",
		Capabilities: SandboxCapabilities{PersistentHome: true},
	}
}

func dockerCLI(args ...string) ([]byte, error) {
	c := exec.Command("docker", args...)
	c.Env = append(c.Environ(), "DOCKER_CLI_HINTS=false")
	return c.CombinedOutput()
}

// DockerAvailable reports whether the docker daemon is reachable.
func DockerAvailable() bool {
	_, err := dockerCLI("info", "--format", "{{.ServerVersion}}")
	return err == nil
}

func (p *DockerProvider) Provision(req ProvisionRequest, _ AdapterContext) (ComputerRef, error) {
	if req.BotID == "" {
		return ComputerRef{}, fmt.Errorf("botId required")
	}
	p.mu.Lock()
	p.seq++
	id := fmt.Sprintf("docker-%d", p.seq)
	name := "lafaking-sbx-" + id
	p.names[id] = name
	p.mu.Unlock()

	if out, err := dockerCLI("run", "-d", "--name", name,
		"--workdir", DockerWorkspace,
		"--security-opt", "no-new-privileges",
		"--cap-drop", "ALL",
		"--pids-limit", "256",
		"--memory", "512m",
		p.Image, "sleep", "infinity"); err != nil {
		return ComputerRef{}, fmt.Errorf("docker run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return ComputerRef{ID: id, BotID: req.BotID, Kind: "docker", ProviderRef: "docker://" + name, Fresh: true}, nil
}

func (p *DockerProvider) container(ref ComputerRef) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name, ok := p.names[ref.ID]
	if !ok {
		return "", fmt.Errorf("sandbox not found")
	}
	if p.stopped[ref.ID] {
		return "", fmt.Errorf("sandbox is stopped")
	}
	return name, nil
}

func (p *DockerProvider) IsRunning(ref ComputerRef, _ AdapterContext) (bool, error) {
	p.mu.Lock()
	name, ok := p.names[ref.ID]
	p.mu.Unlock()
	if !ok {
		return false, nil
	}
	out, err := dockerCLI("inspect", "-f", "{{.State.Running}}", name)
	if err != nil {
		return false, nil
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

func (p *DockerProvider) Prepare(ref ComputerRef, _ AdapterContext) error {
	name, err := p.container(ref)
	if err != nil {
		return err
	}
	_, err = dockerCLI("exec", name, "mkdir", "-p", DockerWorkspace)
	return err
}

func (p *DockerProvider) Execute(ref ComputerRef, req CommandRequest, actx AdapterContext) (<-chan ProcessEvent, error) {
	name, err := p.container(ref)
	if err != nil {
		return nil, err
	}
	if len(req.Argv) == 0 {
		return nil, fmt.Errorf("argv required")
	}
	joined := strings.Join(req.Argv, " ")
	if cat := SecurityGuardRefusal(joined); cat != "" {
		return nil, fmt.Errorf("%w (%s)", errBlocked, cat)
	}
	if v := EvaluateHostCommand(req.Argv); !v.Allowed {
		return nil, fmt.Errorf("%s", v.Reason)
	}
	timeout := 30 * time.Second
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(contextOr(actx.Ctx), timeout)

	cmd := exec.CommandContext(ctx, "docker", execArgs(name, req)...)
	cmd.Env = append(cmd.Environ(), "DOCKER_CLI_HINTS=false")
	cmd.Env = append(cmd.Env, envSlice(req.Env)...)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	out := make(chan ProcessEvent, 32)
	go func() {
		defer close(out)
		defer cancel()
		pump := func(rd io.Reader, t string) {
			sc := bufio.NewScanner(rd)
			sc.Buffer(make([]byte, 64*1024), 1024*1024)
			for sc.Scan() {
				select {
				case out <- ProcessEvent{Type: t, Data: sc.Text() + "\n"}:
				case <-ctx.Done():
					return
				}
			}
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); pump(stdout, "stdout") }()
		go func() { defer wg.Done(); pump(stderr, "stderr") }()
		wg.Wait()
		code := 0
		if err := cmd.Wait(); err != nil {
			code = 1
			if ctx.Err() != nil {
				select {
				case out <- ProcessEvent{Type: "stderr", Data: "command timed out\n"}:
				default:
				}
			}
		}
		out <- ProcessEvent{Type: "exit", Code: code}
	}()
	return out, nil
}

// execArgs builds `docker exec [envflags] name -- argv`.
func execArgs(name string, req CommandRequest) []string {
	args := []string{"exec"}
	if req.Cwd != "" {
		args = append(args, "-w", req.Cwd)
	}
	for _, k := range req.UnsetEnv {
		args = append(args, "--env", k+"=")
	}
	args = append(args, name)
	return append(args, req.Argv...)
}

func envSlice(env map[string]string) []string {
	var out []string
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func contextOr(c context.Context) context.Context {
	if c == nil {
		return context.Background()
	}
	return c
}

// resolvePath maps sandbox-relative paths under /workspace and rejects escapes.
// 相对路径一律钉在 /workspace 下（../../ 不逃逸）；绝对路径必须落在 /workspace 内。
func resolvePath(pth string) (string, error) {
	if pth == "" {
		return DockerWorkspace, nil
	}
	if !path.IsAbs(pth) {
		pth = DockerWorkspace + "/" + pth // 相对路径钉在 /workspace 下
	}
	pth = path.Clean(pth)
	if pth != DockerWorkspace && !strings.HasPrefix(pth, DockerWorkspace+"/") {
		return "", fmt.Errorf("path outside workspace: %s", pth)
	}
	return pth, nil
}

func (p *DockerProvider) ListFiles(ref ComputerRef, dirPath string, _ AdapterContext) ([]FileEntry, error) {
	name, err := p.container(ref)
	if err != nil {
		return nil, err
	}
	abs, err := resolvePath(dirPath)
	if err != nil {
		return nil, err
	}
	out, err := dockerCLI("exec", name, "sh", "-c",
		`for f in `+abs+`/* ; do [ -e "$f" ] || continue; if [ -d "$f" ]; then echo "d 0 $f"; else echo "f $(wc -c <"$f") $f"; fi; done`)
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("docker list: %v: %s", err, strings.TrimSpace(string(out)))
	}
	var entries []FileEntry
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var typ string
		var size int64
		var pth string
		if _, err := fmt.Sscanf(line, "%s %d %s", &typ, &size, &pth); err != nil {
			continue
		}
		entries = append(entries, FileEntry{
			Name: path.Base(pth), Path: strings.TrimPrefix(pth, DockerWorkspace+"/"),
			Type: map[string]string{"d": "directory", "f": "file"}[typ],
			Size: size,
		})
	}
	return entries, nil
}

func (p *DockerProvider) ReadFile(ref ComputerRef, pth string, _ AdapterContext) ([]byte, error) {
	name, err := p.container(ref)
	if err != nil {
		return nil, err
	}
	abs, err := resolvePath(pth)
	if err != nil {
		return nil, err
	}
	out, err := dockerCLI("exec", name, "cat", abs)
	if err != nil {
		return nil, fmt.Errorf("docker cat: %v", err)
	}
	return out, nil
}

func (p *DockerProvider) WriteFile(ref ComputerRef, f PortableFile, _ AdapterContext) error {
	name, err := p.container(ref)
	if err != nil {
		return err
	}
	abs, err := resolvePath(f.Path)
	if err != nil {
		return err
	}
	cmd := exec.Command("docker", "exec", "-i", name, "sh", "-c",
		"mkdir -p $(dirname "+abs+") && cat > "+abs)
	cmd.Env = append(cmd.Environ(), "DOCKER_CLI_HINTS=false")
	cmd.Stdin = strings.NewReader(string(f.Content))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker write: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (p *DockerProvider) ExportWorkspace(ref ComputerRef, actx AdapterContext) ([]PortableFile, error) {
	entries, err := p.ListFilesRecursive(ref, DockerWorkspace, actx)
	if err != nil {
		return nil, err
	}
	var out []PortableFile
	for _, e := range entries {
		data, err := p.ReadFile(ref, e.Path, actx)
		if err != nil {
			continue // 损坏/权限文件跳过
		}
		out = append(out, PortableFile{Path: e.Path, Content: data})
	}
	return out, nil
}

// ListFilesRecursive walks all files under dir (used by ExportWorkspace).
func (p *DockerProvider) ListFilesRecursive(ref ComputerRef, dir string, actx AdapterContext) ([]FileEntry, error) {
	name, err := p.container(ref)
	if err != nil {
		return nil, err
	}
	out, err := dockerCLI("exec", name, "find", dir, "-type", "f")
	if err != nil {
		return nil, fmt.Errorf("docker find: %v", err)
	}
	var entries []FileEntry
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		entries = append(entries, FileEntry{
			Name: path.Base(line), Type: "file",
			Path: strings.TrimPrefix(line, DockerWorkspace+"/"),
		})
	}
	return entries, nil
}

func (p *DockerProvider) ImportWorkspace(ref ComputerRef, files []PortableFile, actx AdapterContext) error {
	for _, f := range files {
		if err := p.WriteFile(ref, f, actx); err != nil {
			return err
		}
	}
	return nil
}

func (p *DockerProvider) Stop(ref ComputerRef, _ AdapterContext) error {
	p.mu.Lock()
	name, ok := p.names[ref.ID]
	if ok {
		p.stopped[ref.ID] = true
	}
	p.mu.Unlock()
	if !ok {
		return fmt.Errorf("sandbox not found")
	}
	if out, err := dockerCLI("stop", "-t", "5", name); err != nil {
		return fmt.Errorf("docker stop: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (p *DockerProvider) Destroy(ref ComputerRef, _ AdapterContext) error {
	p.mu.Lock()
	name, ok := p.names[ref.ID]
	if ok {
		delete(p.names, ref.ID)
		delete(p.stopped, ref.ID)
	}
	p.mu.Unlock()
	if !ok {
		return fmt.Errorf("sandbox not found")
	}
	_, _ = dockerCLI("rm", "-f", name) // 已停止也强制删
	return nil
}

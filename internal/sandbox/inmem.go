package sandbox

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
)

// InMemoryProvider is the deterministic offline provider used by tests and
// conformance runs (mirror of upstream InMemorySandboxProvider).
type InMemoryProvider struct {
	mu       sync.Mutex
	seq      int
	machines map[string]*memMachine
}

type memMachine struct {
	ref      ComputerRef
	files    map[string][]byte
	running  bool
	prepared bool
}

func NewInMemoryProvider() *InMemoryProvider {
	return &InMemoryProvider{machines: map[string]*memMachine{}}
}

func (p *InMemoryProvider) Describe() AdapterDescriptor {
	return AdapterDescriptor{
		ID: "in-memory", ContractVersion: "1", AdapterVersion: "0.1.0",
		Capabilities: SandboxCapabilities{PTY: false, Snapshots: false, PersistentHome: true},
	}
}

func (p *InMemoryProvider) Provision(req ProvisionRequest, ctx AdapterContext) (ComputerRef, error) {
	if req.BotID == "" {
		return ComputerRef{}, errors.New("botId required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	ref := ComputerRef{
		ID: fmt.Sprintf("mem-%d", p.seq), BotID: req.BotID, Kind: "memory",
		ProviderRef: "inmem://" + fmt.Sprintf("mem-%d", p.seq), Fresh: true,
	}
	p.machines[ref.ID] = &memMachine{ref: ref, files: map[string][]byte{}, running: true}
	return ref, nil
}

func (p *InMemoryProvider) IsRunning(ref ComputerRef, _ AdapterContext) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, ok := p.machines[ref.ID]
	if !ok {
		return false, nil
	}
	return m.running, nil
}

func (p *InMemoryProvider) Prepare(ref ComputerRef, _ AdapterContext) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, ok := p.machines[ref.ID]
	if !ok {
		return errors.New("sandbox not found")
	}
	m.prepared = true
	return nil
}

func (p *InMemoryProvider) get(ref ComputerRef) (*memMachine, error) {
	m, ok := p.machines[ref.ID]
	if !ok {
		return nil, errors.New("sandbox not found")
	}
	if !m.running {
		return nil, errors.New("sandbox is stopped")
	}
	if !m.prepared {
		return nil, errors.New("sandbox not prepared")
	}
	return m, nil
}

func (p *InMemoryProvider) Execute(ref ComputerRef, req CommandRequest, ctx AdapterContext) (<-chan ProcessEvent, error) {
	p.mu.Lock()
	m, err := p.get(ref)
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	joined := strings.Join(req.Argv, " ")
	if cat := SecurityGuardRefusal(joined); cat != "" {
		return nil, fmt.Errorf("%w (%s)", errBlocked, cat)
	}
	if v := EvaluateHostCommand(req.Argv); !v.Allowed {
		return nil, fmt.Errorf("%s", v.Reason)
	}
	out := make(chan ProcessEvent, 8)
	go func() {
		defer close(out)
		stdout := p.runCommand(m, req)
		if stdout != "" {
			out <- ProcessEvent{Type: "stdout", Data: stdout}
		}
		out <- ProcessEvent{Type: "exit", Code: 0}
	}()
	return out, nil
}

func (p *InMemoryProvider) runCommand(m *memMachine, req CommandRequest) string {
	if len(req.Argv) == 0 {
		return ""
	}
	switch req.Argv[0] {
	case "echo":
		return strings.Join(req.Argv[1:], " ") + "\n"
	case "cat":
		if len(req.Argv) > 1 {
			if data, ok := m.files[req.Argv[1]]; ok {
				return string(data)
			}
		}
	case "ls":
		dir := "."
		if len(req.Argv) > 1 {
			dir = req.Argv[1]
		}
		var names []string
		for k := range m.files {
			d := path.Dir(k)
			if d == dir || (dir == "." && !strings.Contains(k, "/")) {
				names = append(names, path.Base(k))
			}
		}
		sort.Strings(names)
		return strings.Join(names, "\n") + "\n"
	}
	return ""
}

func (p *InMemoryProvider) ListFiles(ref ComputerRef, dirPath string, _ AdapterContext) ([]FileEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, err := p.get(ref)
	if err != nil {
		return nil, err
	}
	if dirPath == "/" {
		dirPath = ""
	}
	seen := map[string]FileEntry{}
	for k, v := range m.files {
		d := path.Dir(k)
		for d != "" && d != dirPath && strings.HasPrefix(d, dirPath) {
			d = path.Dir(d) // surface intermediate directories
		}
		if d == dirPath {
			name := path.Base(k)
			if strings.Contains(strings.TrimPrefix(strings.TrimPrefix(k, dirPath), "/"), "/") {
				seen[name] = FileEntry{Name: name, Path: d + "/" + name, Type: "directory"}
				continue
			}
			seen[name] = FileEntry{Name: name, Path: k, Type: "file", Size: int64(len(v))}
		}
	}
	var out []FileEntry
	for _, e := range seen {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (p *InMemoryProvider) ReadFile(ref ComputerRef, pth string, _ AdapterContext) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, err := p.get(ref)
	if err != nil {
		return nil, err
	}
	data, ok := m.files[pth]
	if !ok {
		return nil, errors.New("no such file")
	}
	return data, nil
}

func (p *InMemoryProvider) WriteFile(ref ComputerRef, f PortableFile, _ AdapterContext) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, err := p.get(ref)
	if err != nil {
		return err
	}
	m.files[f.Path] = f.Content
	return nil
}

func (p *InMemoryProvider) ExportWorkspace(ref ComputerRef, _ AdapterContext) ([]PortableFile, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, err := p.get(ref)
	if err != nil {
		return nil, err
	}
	var out []PortableFile
	for k, v := range m.files {
		out = append(out, PortableFile{Path: k, Content: append([]byte(nil), v...)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (p *InMemoryProvider) ImportWorkspace(ref ComputerRef, files []PortableFile, _ AdapterContext) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, err := p.get(ref)
	if err != nil {
		return err
	}
	for _, f := range files {
		m.files[f.Path] = f.Content
	}
	return nil
}

func (p *InMemoryProvider) Stop(ref ComputerRef, _ AdapterContext) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, ok := p.machines[ref.ID]
	if !ok {
		return errors.New("sandbox not found")
	}
	m.running = false
	return nil
}

func (p *InMemoryProvider) Destroy(ref ComputerRef, _ AdapterContext) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.machines[ref.ID]; !ok {
		return errors.New("sandbox not found")
	}
	delete(p.machines, ref.ID)
	return nil
}

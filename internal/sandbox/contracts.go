// Package sandbox is a Go port of @mosen/sandbox-kit contracts (Apache-2.0):
// provider-neutral AI computer sandbox interface, deterministic offline
// conformance suite, and the hard security guard.
package sandbox

import "context"

type ComputerSize string

const (
	SizeCompact  ComputerSize = "compact"
	SizeStandard ComputerSize = "standard"
	SizeLarge    ComputerSize = "large"
	SizeXLarge   ComputerSize = "xlarge"
)

type ComputerKind = string // docker | incus | kubernetes | e2b | daytona | desktop | memory | custom

// AdapterDescriptor mirrors upstream contract metadata.
type AdapterDescriptor struct {
	ID              string              `json:"id"`
	ContractVersion string              `json:"contractVersion"` // must be "1"
	AdapterVersion  string              `json:"adapterVersion"`
	Capabilities    SandboxCapabilities `json:"capabilities"`
}

type SandboxCapabilities struct {
	Graphical      bool `json:"graphical"`
	PTY            bool `json:"pty"`
	Snapshots      bool `json:"snapshots"`
	Takeover       bool `json:"takeover"`
	PersistentHome bool `json:"persistentHome"`
	MultiScreen    bool `json:"multiScreen,omitempty"`
}

// AdapterContext mirrors upstream (AbortSignal -> context.Context).
type AdapterContext struct {
	OperationID string
	TraceID     string
	SpaceID     string
	UserID      string
	BotID       string
	RunID       string
	Ctx         context.Context
}

type ComputerRef struct {
	ID          string       `json:"id"`
	BotID       string       `json:"botId"`
	Kind        ComputerKind `json:"kind"`
	ProviderRef string       `json:"providerRef"`
	Fresh       bool         `json:"fresh,omitempty"`
}

type CommandRequest struct {
	Argv      []string          `json:"argv"`
	Cwd       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	UnsetEnv  []string          `json:"unsetEnv,omitempty"`
	TimeoutMs int64             `json:"timeoutMs,omitempty"`
}

// ProcessEvent stream item: Type stdout|stderr|exit.
type ProcessEvent struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	Code int    `json:"code,omitempty"`
}

type FileEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"` // file | directory
	Size int64  `json:"size,omitempty"`
}

type PortableFile struct {
	Path       string `json:"path"`
	Content    []byte `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

type ProvisionRequest struct {
	BotID        string       `json:"botId"`
	HomePath     string       `json:"homePath"`
	ProviderRef  string       `json:"providerRef,omitempty"`
	ProviderKind ComputerKind `json:"providerKind,omitempty"`
	Size         ComputerSize `json:"size,omitempty"`
	Timezone     string       `json:"timezone,omitempty"`
	Language     string       `json:"language,omitempty"`
}

// SandboxProvider mirrors upstream SandboxProvider.
type SandboxProvider interface {
	Describe() AdapterDescriptor
	Provision(ProvisionRequest, AdapterContext) (ComputerRef, error)
	IsRunning(ComputerRef, AdapterContext) (bool, error)
	Prepare(ComputerRef, AdapterContext) error
	Execute(ComputerRef, CommandRequest, AdapterContext) (<-chan ProcessEvent, error)
	ListFiles(ComputerRef, string, AdapterContext) ([]FileEntry, error)
	ReadFile(ComputerRef, string, AdapterContext) ([]byte, error)
	WriteFile(ComputerRef, PortableFile, AdapterContext) error
	ExportWorkspace(ComputerRef, AdapterContext) ([]PortableFile, error)
	ImportWorkspace(ComputerRef, []PortableFile, AdapterContext) error
	Stop(ComputerRef, AdapterContext) error
	Destroy(ComputerRef, AdapterContext) error
}

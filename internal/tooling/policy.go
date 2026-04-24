package tooling

// ToolingPolicy controls which tool sources are permitted on this runner host.
type ToolingPolicy interface {
	AllowProvision(tool, version string) bool
	AllowSystemPath(tool, path string) bool
	// RunnerMode returns "host" for self-hosted runners and "container" for hosted
	// enterprise runners where Assure provisions the execution environment.
	RunnerMode() string
}

// DefaultPolicy permits all tool sources (suitable for local dev / self-hosted).
type DefaultPolicy struct{}

func (DefaultPolicy) AllowProvision(tool, version string) bool { return true }
func (DefaultPolicy) AllowSystemPath(tool, path string) bool   { return true }
func (DefaultPolicy) RunnerMode() string                        { return "host" }

// ContainerPolicy denies all host-local tool sources.
// Used in hosted enterprise environments where tools are pre-baked into the container image.
type ContainerPolicy struct{}

func (ContainerPolicy) AllowProvision(tool, version string) bool { return false }
func (ContainerPolicy) AllowSystemPath(tool, path string) bool   { return false }
func (ContainerPolicy) RunnerMode() string                        { return "container" }

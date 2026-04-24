package tooling

// No imports needed — error messages are pre-formatted by the caller.

// MissingPrerequisiteError is returned when a required runtime tool (e.g. node, npm)
// is absent from the host and no container runner is available.
type MissingPrerequisiteError struct {
	Tool    string
	Message string
}

func (e *MissingPrerequisiteError) Error() string { return e.Message }

// UnsupportedPackageManagerError is returned when a Playwright repo uses a package
// manager that is not supported in MVP (yarn, pnpm, or unknown/no lockfile).
type UnsupportedPackageManagerError struct {
	PackageManager string
	Message        string
}

func (e *UnsupportedPackageManagerError) Error() string { return e.Message }

// PolicyDeniedToolError is returned when the active ToolingPolicy blocks access to a
// system PATH tool that the run would otherwise require.
type PolicyDeniedToolError struct {
	Tool    string
	Message string
}

func (e *PolicyDeniedToolError) Error() string { return e.Message }

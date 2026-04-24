package tooling

import "errors"

// ProvisionedTools holds absolute paths to a Chrome + chromedriver pair
// downloaded together from the Chrome for Testing API.
// In MVP, Provision() returns ErrProvisionNotSupported and the fields are empty.
type ProvisionedTools struct {
	ChromePath string // abs path to chrome binary
	DriverPath string // abs path to chromedriver binary
}

// ErrProvisionNotSupported is returned by Provision in MVP.
var ErrProvisionNotSupported = errors.New(
	"assure_managed provisioning is not enabled in this release; upgrade to Selenium 4.6+ to use Selenium Manager",
)

// Provision downloads and caches Chrome + chromedriver together from the Chrome for Testing API.
// version is the Chrome milestone string (e.g. "120"); pass "" in MVP.
// In MVP this always returns ErrProvisionNotSupported.
// Phase 2: fetches the Chrome for Testing JSON index, downloads the matching Chrome + chromedriver
// pair, verifies SHA256, installs atomically to cache, and returns populated ProvisionedTools.
// Callers inject both CHROME_BIN and CHROMEDRIVER_PATH from the returned paths.
func Provision(name, version, goos, goarch string) (ProvisionedTools, error) {
	return ProvisionedTools{}, ErrProvisionNotSupported
}

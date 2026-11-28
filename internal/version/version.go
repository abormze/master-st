package version

const (
	Name    = "Master ST"
	Version = "1.0.8"
)

// Build is injected at link time (-X masterst/internal/version.Build=...).
var Build = "dev"

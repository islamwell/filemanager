package services

// AppVersion constants track the current semantic version and update timestamp.
const (
	Version   = "v1.0.20"
	UpdatedAt = "2026-12-20 22:24"
)

// GetFooterVersion returns the formatted version string for the HTML footer.
func GetFooterVersion() string {
	return Version + " (updated " + UpdatedAt + ")"
}

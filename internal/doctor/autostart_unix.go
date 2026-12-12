//go:build unix

package doctor

// autostartInstalled reports whether the autostart definition file is present
// (the launchd plist on macOS, the systemd unit on Linux). Windows overrides
// this (autostart_windows.go) with an SCM/registry query - its artefact is
// not a file.
func autostartInstalled(path string) bool {
	return fileExists(path)
}

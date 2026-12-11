package icon

import _ "embed"

// DeejLogo contains the original Windows application icon.
//
//go:embed assets/logo.ico
var DeejLogo []byte

// EditConfig is the icon for the configuration menu item.
//
//go:embed assets/edit-config.ico
var EditConfig []byte

// RefreshSessions is the icon for the audio rescan menu item.
//
//go:embed assets/refresh-sessions.ico
var RefreshSessions []byte

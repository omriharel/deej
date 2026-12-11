package icon

import _ "embed"

// Tray contains the PNG icon used by the Linux tray and notifications.
//
//go:embed assets/tray.png
var Tray []byte

const NotificationExtension = ".png"

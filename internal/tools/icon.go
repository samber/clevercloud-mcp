package tools

import (
	"encoding/base64"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// iconMIMEType is the media type of the embedded icon.
	iconMIMEType = "image/svg+xml"
	// iconSizeAny is the MCP size hint for scalable formats such as SVG.
	iconSizeAny = "any"
	// iconSVG is the same mark as site/public/favicon.svg; a test keeps both in
	// sync. It is inlined as a data URI so clients show it without fetching a
	// URL, which works for self-hosted instances too.
	iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128"><polygon points="60,90.0 26,114.0 20.8,113.1 16.1,110.6 12.5,106.6 10.4,101.7" fill="#E0625B"/><polygon points="60,90.0 10.4,101.7 10.1,96.4 11.5,91.3 14.5,86.9 18.7,83.8 23.8,82.2" fill="#F19175"/><polygon points="60,90.0 23.8,82.2 29.1,82.3 28.1,75.8 28.4,69.3 30,62.9" fill="#F19175"/><polygon points="60,90.0 30,62.9 32.9,57.0 36.9,51.8 42,47.6 47.7,44.4" fill="#E87A68"/><polygon points="60,90.0 47.7,44.4 54,42.6 60.6,42.0 67.1,42.8 73.3,44.9 79,48.2" fill="#E0625B"/><polygon points="60,90.0 79,48.2 83.9,52.7 87.7,58.0 90.4,64.0 91.8,70.4" fill="#D74D4E"/><polygon points="60,90.0 91.8,70.4 99.9,70.3 107.5,73.2 113.5,78.7 117.1,85.9" fill="#CF3942"/><polygon points="60,90.0 117.1,85.9 117.9,94.0 115.7,101.8 110.8,108.2 104,112.5 96,114.0" fill="#AB2B4A"/><polygon points="60,90.0 96,114.0 78,114.0 61,114.0 44,114.0 26,114.0" fill="#BD3246"/><polygon points="108,80 127,80 127,87 108,87" fill="#7A1A44"/><polygon points="108,96 127,96 127,103 108,103" fill="#7A1A44"/></svg>`
)

// serverIcons returns the icons advertised in the server's implementation info.
func serverIcons() []mcp.Icon {
	return []mcp.Icon{{
		Source:   "data:" + iconMIMEType + ";base64," + base64.StdEncoding.EncodeToString([]byte(iconSVG)),
		MIMEType: iconMIMEType,
		Sizes:    []string{iconSizeAny},
	}}
}

package tools

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"
)

const (
	// siteFaviconPath is the website icon the MCP icon must match.
	siteFaviconPath = "../../site/public/favicon.svg"
	// iconMaxBytes keeps the data URI small: it is sent in every initialize response.
	iconMaxBytes = 2048
	// iconViewBox is the 128-unit grid the mark is drawn on; it scales crisply to 16 and 32 px.
	iconViewBox = "0 0 128 128"
)

// normalizeSpace collapses every whitespace run to one space, so formatting differences do not count.
func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func TestIconSVGIsValidXML(t *testing.T) {
	t.Parallel()

	var root struct {
		XMLName xml.Name
		ViewBox string `xml:"viewBox,attr"`
	}
	if err := xml.Unmarshal([]byte(iconSVG), &root); err != nil {
		t.Fatalf("iconSVG is not valid XML: %v", err)
	}

	if root.XMLName.Local != "svg" || root.ViewBox != iconViewBox {
		t.Fatalf("root = %s viewBox=%q, want svg viewBox=%q", root.XMLName.Local, root.ViewBox, iconViewBox)
	}
}

func TestIconSVGMatchesFavicon(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(siteFaviconPath)
	if err != nil {
		t.Fatalf("read favicon: %v", err)
	}

	if normalizeSpace(string(b)) != normalizeSpace(iconSVG) {
		t.Fatalf("iconSVG differs from %s", siteFaviconPath)
	}
}

func TestIconSVGUnder2KB(t *testing.T) {
	t.Parallel()

	if n := len(iconSVG); n > iconMaxBytes {
		t.Fatalf("iconSVG is %d bytes, want at most %d", n, iconMaxBytes)
	}
}

func TestServerAdvertisesIcon(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations))

	info := h.session.InitializeResult().ServerInfo
	if len(info.Icons) != 1 || !strings.HasPrefix(info.Icons[0].Source, "data:image/svg+xml;base64,") {
		t.Fatalf("server icons = %+v", info.Icons)
	}
}

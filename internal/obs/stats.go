package obs

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

// Values of the source label of mcp_clients: how the client registered.
const (
	ClientCIMD = mcpauth.ClientSourceCIMD
	ClientDCR  = mcpauth.ClientSourceDCR
)

// ClientSources lists the values of the source label of mcp_clients.
var ClientSources = []string{ClientCIMD, ClientDCR}

const (
	labelSource = "source"

	// configPrefix starts the name of every setting gauge, so they sort
	// together and never collide with a runtime metric.
	configPrefix = "config_"
)

// Setting is one configured value of the instance, exposed as its own gauge
// named config_<Name>. Value is a number: a duration in seconds, a size in
// bytes, a boolean as 0 or 1 (see Flag). Never a secret or an identifier.
type Setting struct {
	Name, Help string
	Value      float64
}

// Flag converts a boolean setting to its gauge value.
func Flag(on bool) float64 {
	if on {
		return 1
	}

	return 0
}

// RegisterConfig registers one gauge per setting on reg and sets it. The
// values never change while the process runs, so nothing refreshes them. It
// panics when a name is already registered, which only a wiring bug can cause.
func RegisterConfig(reg prometheus.Registerer, settings []Setting) {
	for _, s := range settings {
		g := prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Name: configPrefix + s.Name, Help: s.Help,
		})
		g.Set(s.Value)
		reg.MustRegister(g)
	}
}

package clever

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// Env values are raw secrets: no format verb and no slog call may print them.
func TestEnvTypes_Redact(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t-env-value"

	values := map[string]any{
		"EnvVar":       EnvVar{Name: "DB_PASSWORD", Value: secret},
		"EnvSet":       EnvSet{{Name: "DB_PASSWORD", Value: secret}},
		"LinkedEnvVar": LinkedEnvVar{AddonID: "addon_1", Name: "PG_PASSWORD", Value: secret},
		"*EnvVar":      &EnvVar{Name: "DB_PASSWORD", Value: secret},
	}

	for name, v := range values {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
				if out := fmt.Sprintf(verb, v); strings.Contains(out, secret) {
					t.Errorf("%s printed the value: %s", verb, out)
				}
			}

			var buf bytes.Buffer

			slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", slog.Any("env", v))
			slog.New(slog.NewTextHandler(&buf, nil)).Info("x", slog.Any("env", v))

			if strings.Contains(buf.String(), secret) {
				t.Errorf("slog printed the value: %s", buf.String())
			}
		})
	}
}

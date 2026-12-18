package cellar

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

const (
	// EnvHost is the variable of a Cellar add-on that holds its endpoint.
	EnvHost = "CELLAR_ADDON_HOST"
	// EnvKeyID is the variable that holds the access key id.
	EnvKeyID = "CELLAR_ADDON_KEY_ID"
	// EnvKeySecret is the variable that holds the secret access key.
	EnvKeySecret = "CELLAR_ADDON_KEY_SECRET" //nolint:gosec // G101: the name of a variable, not a credential.

	// redacted replaces every credential in every printed form.
	redacted = "[redacted]"

	// maxCredentialBytes bounds the key id and the secret: real ones are about 20
	// and 40 characters, and a longer value is not a Cellar key.
	maxCredentialBytes = 256
	// maxHostBytes is the longest DNS name.
	maxHostBytes = 253

	schemeHTTPS = "https://"
)

// allowedHostSuffixes are the domains a Cellar endpoint may belong to. The
// endpoint comes from the add-on's environment and the server sends a signed
// request to it, so only Clever Cloud's own domains are accepted.
var allowedHostSuffixes = []string{".clever-cloud.com", ".clever.cloud"}

// hostPattern is a plain DNS name of at least two labels: no port, no path, no
// userinfo, no IP literal.
var hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

var (
	// ErrHostNotAllowed refuses an endpoint that is not a plain Clever Cloud host name.
	ErrHostNotAllowed = errors.New("cellar: the endpoint is not a Clever Cloud host name")
	// ErrBadCredentials refuses a key id or secret that is empty or cannot be a Cellar key.
	ErrBadCredentials = errors.New("cellar: the access key is missing or malformed")
	// ErrNotCellar means an add-on's environment holds no Cellar endpoint or key:
	// the add-on is not a Cellar object storage add-on.
	ErrNotCellar = errors.New("cellar: this add-on has no Cellar endpoint and keys in its environment")
)

// Credentials are one Cellar add-on's endpoint and access key. Every way of
// printing them shows [redacted], so no format verb or log call can leak one.
type Credentials struct {
	// Host is the endpoint's DNS name, without scheme, port or path.
	Host string
	// KeyID and Secret are the access key id and the secret access key.
	KeyID  string
	Secret string
}

// String implements fmt.Stringer.
func (Credentials) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (Credentials) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (Credentials) LogValue() slog.Value { return slog.StringValue(redacted) }

// NewCredentials checks and normalises the three values of a Cellar add-on's
// environment. host may carry the https:// scheme and a trailing slash, both
// dropped; any other scheme, a port, a path or a host outside Clever Cloud's
// domains is refused.
func NewCredentials(host, keyID, secret string) (Credentials, error) {
	h, err := normaliseHost(host)
	if err != nil {
		return Credentials{}, err
	}

	if !plainSecret(keyID) || !plainSecret(secret) {
		return Credentials{}, ErrBadCredentials
	}

	return Credentials{Host: h, KeyID: keyID, Secret: secret}, nil
}

// normaliseHost trims the scheme and slash an add-on's host value may carry and
// checks the result with validHost.
func normaliseHost(host string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, schemeHTTPS)
	h = strings.TrimSuffix(h, "/")

	if err := validHost(h); err != nil {
		return "", err
	}

	return h, nil
}

// validHost reports whether h is a plain DNS name under an allowed domain.
func validHost(h string) error {
	if h == "" || len(h) > maxHostBytes || !hostPattern.MatchString(h) {
		return ErrHostNotAllowed
	}

	for _, suffix := range allowedHostSuffixes {
		if strings.HasSuffix(h, suffix) {
			return nil
		}
	}

	return fmt.Errorf("%w: not under a Clever Cloud domain", ErrHostNotAllowed)
}

// plainSecret reports whether s can be a key id or a secret: non-empty, bounded,
// printable ASCII without spaces.
func plainSecret(s string) bool {
	if s == "" || len(s) > maxCredentialBytes {
		return false
	}

	for i := range len(s) {
		if c := s[i]; c <= ' ' || c > '~' {
			return false
		}
	}

	return true
}

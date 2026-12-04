package cleverauth

import "github.com/samber/clevercloud-mcp/internal/clever"

// MaxResourcesListedPerOrg and MaxOrgsListed let the tests build accounts just
// over the caps.
const (
	MaxResourcesListedPerOrg = maxResourcesListedPerOrg
	MaxOrgsListed            = maxOrgsListed
	MaxNameRunes             = maxNameRunes
)

// MaxRerenders is the number of re-renders one sign-in may cause.
const (
	MaxRerenders  = maxRerenders
	SessionTTL    = signInLifetime
	BindingCookie = bindingCookieName
)

// OpenSession reports whether sealed opens as the session of pendingID.
func OpenSession(u *Upstream, pendingID, sealed string) bool {
	_, ok := u.openSession(pendingID, sealed)
	return ok
}

// DecryptAsParked opens ct the way a parked request-token secret is opened.
func DecryptAsParked(u *Upstream, pendingID string, ct []byte) error {
	_, err := u.kr.Decrypt(ct, aad(parkedAAD, pendingID))
	return err
}

// OpenParked opens the request token and secret that Start parked for the
// sign-in pendingID.
func OpenParked(u *Upstream, pendingID string, appData []byte) (clever.Credentials, error) {
	return u.openParked(pendingID, appData)
}

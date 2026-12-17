package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// The tools that name several applications check the whole call against the
// connection's grant before anything is charged or sent: a call that names one
// application outside the selection is refused as a whole, so the assistant
// never has to guess what half of a change ran. The client's wall still checks
// every request; this is the early check, and the wall stays the source of truth.

const (
	// msgPreflightRefusedPrefix opens the refusal of a call with an item outside the grant.
	msgPreflightRefusedPrefix = "refused as a whole, nothing was sent and the items were not charged: "
	// msgPreflightRefusedSuffix says what to do next.
	msgPreflightRefusedSuffix = "; take those out of the call and send it again"
)

// grantTarget is one application a call names, with the label the refusal uses
// for it ("item 2", "application_b").
type grantTarget struct {
	label string
	org   string
	app   string
}

// indexedTargets labels the applications of a list "item 0", "item 1"...
func indexedTargets(label string, n int, at func(i int) (org, app string)) []grantTarget {
	out := make([]grantTarget, 0, n)

	for i := range n {
		org, app := at(i)
		out = append(out, grantTarget{label: label + " " + strconv.Itoa(i), org: org, app: app})
	}

	return out
}

// grantRef is one reference a call names, with the label the refusal uses for it.
type grantRef struct {
	label string
	ref   grants.Ref
}

// checkGrant refuses the call as a whole when the grant of the call in ctx does
// not allow class on every application it names. It sends nothing and charges
// nothing. A context without call state (a body called directly by a test) is
// not checked: the client's wall still is.
func checkGrant(ctx context.Context, class grants.Class, targets []grantTarget) error {
	refs := make([]grantRef, 0, len(targets))
	for _, t := range targets {
		refs = append(refs, grantRef{label: t.label, ref: grants.Ref{Kind: grants.KindApp, Org: t.org, ID: t.app}})
	}

	return checkRefs(ctx, class, refs)
}

// checkRefs is checkGrant for any reference: an application, an add-on or an
// organisation (a create names the organisation it creates in).
func checkRefs(ctx context.Context, class grants.Class, refs []grantRef) error {
	st, ok := stateFrom(ctx)
	if !ok || st.userID == "" {
		return nil
	}

	// Labels are grouped by reason, in the order each reason first appears.
	var (
		reasons []string
		byWhy   = map[string][]string{}
	)

	for _, r := range refs {
		err := st.grant.Allows(class, r.ref)
		if err == nil {
			continue
		}

		why := reasonOf(err)
		if _, seen := byWhy[why]; !seen {
			reasons = append(reasons, why)
		}

		byWhy[why] = append(byWhy[why], r.label)
	}

	if len(reasons) == 0 {
		return nil
	}

	parts := make([]string, 0, len(reasons))
	for _, why := range reasons {
		parts = append(parts, fmt.Sprintf("%s: %s", strings.Join(byWhy[why], ", "), why))
	}

	return refusal(msgPreflightRefusedPrefix + strings.Join(parts, "; ") + msgPreflightRefusedSuffix)
}

// reasonOf words a grant error as the wall's own refusal does, so the preflight
// and the wall never disagree on the text.
func reasonOf(err error) string {
	if te, ok := errors.AsType[*toolError](mapError(err, false)); ok {
		return te.msg
	}

	return msgNotGrantedResource
}

package clevertest

import (
	"net/http"
	"strconv"
	"strings"
)

const (
	// createdUserPrefix and createdPasswordPrefix name the users the create route makes.
	createdUserPrefix     = "ro_user_"
	createdPasswordPrefix = "ro-secret-"
)

// handleReadOnlyUsers serves the add-on providers' read-only user routes. Like the
// real provider API they carry no organisation: the add-on is found by its
// provider id among the organisations of the caller, and another user's add-on
// answers 404.
func (c *call) handleReadOnlyUsers() {
	c.respond(func() (int, any) {
		a := c.s.addonOfUser(c.userID, c.params["realAddonId"])
		if a == nil || a.NoReadOnlyUsers {
			return errorAnswer(http.StatusNotFound, "add-on not found")
		}

		provider := a.Provider
		if provider == "" {
			provider = defaultProvider
		}

		// The route names its engine; an add-on of another engine is not there.
		if !strings.Contains(c.r.URL.Path, "/"+provider+"/") {
			return errorAnswer(http.StatusNotFound, "add-on not found")
		}

		if c.r.Method == http.MethodPost {
			n := len(a.ReadOnlyUsers) + 1
			u := ReadOnlyUser{Username: createdUserPrefix + strconv.Itoa(n), Password: createdPasswordPrefix + strconv.Itoa(n)}
			a.ReadOnlyUsers = append(a.ReadOnlyUsers, u)

			return http.StatusCreated, map[string]any{"username": u.Username, "password": u.Password}
		}

		out := make([]any, 0, len(a.ReadOnlyUsers))
		for _, u := range a.ReadOnlyUsers {
			out = append(out, map[string]any{"username": u.Username, "password": u.Password})
		}

		return http.StatusOK, out
	})
}

// addonOfUser finds an add-on by its provider-side id in the organisations of
// userID. The caller holds s.mu.
func (s *Server) addonOfUser(userID, realID string) *addonState {
	u, ok := s.users[userID]
	if !ok || realID == "" {
		return nil
	}

	for _, orgID := range u.orgs {
		o := s.orgs[orgID]
		if o == nil {
			continue
		}

		for _, a := range o.addons {
			if a.RealID == realID {
				return a
			}
		}
	}

	return nil
}

package clever

import "testing"

func TestSafePushURL(t *testing.T) {
	t.Parallel()

	const (
		clean  = "https://github.com/o/r.git"
		sshURL = "git+ssh://git@push.example.test/a.git"
	)

	// The inputs hold fake credentials: the test asserts they never survive.
	cases := map[string]string{ //nolint:gosec // G101: fake credentials, asserted to be removed.
		"":                                     "",
		sshURL:                                 sshURL,
		"ssh://git:pw@push.example.test/a.git": "ssh://push.example.test/a.git",
		"https://tok3n:x@github.com/o/r.git":   clean,
		"https://tok3n@github.com/o/r.git":     clean,
		clean:                                  clean,
		"not a url":                            "",
		"git@github.com:o/r.git":               "",
		"://broken":                            "",
		clean + "?access_token=tok3n":          clean,
		clean + "#tok3n":                       clean,
		clean + "?":                            clean,
		"https://tok3n:x@github.com/o/r.git?private_token=tok3n#frag": clean,
		sshURL + "?token=tok3n": sshURL,
	}

	for in, want := range cases {
		if got := safePushURL(in); got != want {
			t.Errorf("safePushURL(%q) = %q, want %q", in, got, want)
		}
	}
}

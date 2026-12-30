// Package jitter draws the random part of a retry wait.
//
// It reads crypto/rand, so no linter has to be told that the value is not
// security sensitive: a retry wait is not, but a CSPRNG costs nothing here.
package jitter

import (
	"crypto/rand"
	"math/big"
	"time"
)

// Under returns a duration in [0, limit). A limit of zero or less, or a
// failure of the system random source, returns 0: the caller then waits its
// base time, which is a valid, merely unspread, retry.
func Under(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}

	n, err := rand.Int(rand.Reader, big.NewInt(int64(limit)))
	if err != nil {
		return 0
	}

	return time.Duration(n.Int64())
}

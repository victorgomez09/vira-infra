package validation

import (
	"crypto/sha256"
	"crypto/subtle"
	"regexp"
)

var Identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

func MatchesToken(got string, expected [32]byte) bool {
	hash := sha256.Sum256([]byte(got))
	return got != "" && subtle.ConstantTimeCompare(hash[:], expected[:]) == 1
}

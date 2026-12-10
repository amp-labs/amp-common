package secrets

import (
	"crypto/sha256"
	"encoding/hex"
)

// fingerprintBytes is how much of the hash a fingerprint keeps: 48 bits tells two values of one credential apart and
// says nothing useful about a random credential.
const fingerprintBytes = 6

// fingerprintDomain keeps these hashes apart from any other SHA-256 of the same text.
const fingerprintDomain = "amp-common/secrets fingerprint v1"

// Fingerprint returns a short hex digest of a credential's value, empty for an empty value. It is what Status
// reports instead of the value: a tool that wrote a new value computes its fingerprint the same way and compares.
// It is a plain hash, so only fingerprint random credentials (keys, tokens, generated passwords), never something
// a person chose.
func Fingerprint(key, value string) string {
	if value == "" {
		return ""
	}

	h := sha256.New()
	h.Write([]byte(fingerprintDomain))
	h.Write([]byte{0})
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write([]byte(value))

	return hex.EncodeToString(h.Sum(nil)[:fingerprintBytes])
}

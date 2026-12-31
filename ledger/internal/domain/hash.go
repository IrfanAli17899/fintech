package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// HashOf returns a hex sha256 of parts, each prefixed with its length, so no
// choice of content can make two different lists hash alike.
func HashOf(parts ...string) string {
	h := sha256.New()
	var n [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

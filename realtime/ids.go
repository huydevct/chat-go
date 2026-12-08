package realtime

import (
	"crypto/rand"
	"encoding/hex"
)

func newConnID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}

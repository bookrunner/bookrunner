package trigger

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

func ExecutionName(runbook, fingerprint string, startsAt time.Time) string {
	base := strings.ReplaceAll(runbook, ".", "-")
	if len(base) > 50 {
		base = base[:50]
	}
	base = strings.TrimRight(base, "-")
	sum := sha256.Sum256([]byte(runbook + "\n" + fingerprint + "\n" + startsAt.UTC().Format(time.RFC3339Nano)))
	return base + "-" + hex.EncodeToString(sum[:])[:12]
}

package service

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// A client resends a request it got no answer for under the same
// Idempotency-Key. The gateway only counts these repeats (routing log
// "idempotency_key_repeat"); billing is unchanged.
const idempotencyRepeatWindow = 10 * time.Minute

var idempotencyKeys = struct {
	sync.Mutex
	seen map[string]time.Time
}{seen: map[string]time.Time{}}

// NoteIdempotencyKeyRepeat records the request's Idempotency-Key and adds a
// routing event when the same user sent that key within the window.
func NoteIdempotencyKeyRepeat(c *gin.Context, userID int, now time.Time) bool {
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key == "" || len(key) > 200 || userID <= 0 {
		return false
	}
	id := strconv.Itoa(userID) + ":" + key
	idempotencyKeys.Lock()
	last, seen := idempotencyKeys.seen[id]
	repeat := seen && now.Sub(last) <= idempotencyRepeatWindow
	idempotencyKeys.seen[id] = now
	if len(idempotencyKeys.seen) > 10000 {
		for k, t := range idempotencyKeys.seen {
			if now.Sub(t) > idempotencyRepeatWindow {
				delete(idempotencyKeys.seen, k)
			}
		}
	}
	idempotencyKeys.Unlock()
	if repeat {
		RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "note", Reason: "idempotency_key_repeat", Source: "client"}})
	}
	return repeat
}

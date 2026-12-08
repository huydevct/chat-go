package syncs

import (
	"strconv"

	"go.laravel.com/web"

	"app/chat"
	"app/models"
)

type Cursors struct {
	Cursors map[string]int64 `json:"cursors"`
	Limit   int              `json:"limit"`
}

// Store answers "here is the last seq I hold of each conversation; what did
// I miss?", the HTTP twin of the WebSocket "sync" frame.
func Store(r *web.Request) *web.Response {
	form, err := r.Bind[Cursors]()
	if err != nil {
		return web.Fail(err)
	}

	cursors := map[int64]int64{}
	for key, seq := range form.Cursors {
		if id, err := strconv.ParseInt(key, 10, 64); err == nil {
			cursors[id] = seq
		}
	}

	deltas, err := chat.Sync(r, r.User[models.User]().ID, cursors, form.Limit)
	if err != nil {
		return web.Fail(err)
	}
	if deltas == nil {
		deltas = []chat.Delta{}
	}

	return web.JSON(map[string]any{"deltas": deltas})
}

package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"go.laravel.com/redis"
)

// Registry layout in Valkey (docs/system-design.md#routing):
//
//	route:u:{user}   SET of node ids the user has connections on
//	node:alive:{n}   connection count, expires NodeTTL after the last heartbeat
//	gw:{n}           pub/sub channel each node subscribes to
//	lastseen:u:{u}   unix ms of the user's last disconnect
const NodeTTL = 15 * time.Second

func routeKey(userID int64) string   { return "route:u:" + strconv.FormatInt(userID, 10) }
func aliveKey(node string) string    { return "node:alive:" + node }
func nodeChannel(node string) string { return "gw:" + node }
func lastSeenKey(userID int64) string {
	return "lastseen:u:" + strconv.FormatInt(userID, 10)
}

// Envelope is what travels on a node's channel: one frame, encoded once, and
// the users on that node it is for.
type Envelope struct {
	Users     []int64         `json:"u"`
	Frame     json.RawMessage `json:"f"`
	CreatedAt int64           `json:"t,omitempty"`
}

// Publish routes a frame to every live connection of the given users,
// wherever their gateway node is, and returns the users with no live node
// (offline). One round trip reads every user's nodes, one checks those nodes
// are alive, then each node gets one PUBLISH carrying all its recipients.
//
// Delivery here is best-effort (pub/sub doesn't buffer). Messages are never
// lost by it, because the database is the source of truth and clients fill
// any seq gap by syncing.
func Publish(ctx context.Context, rdb redis.Client, userIDs []int64, frame Frame, createdAt time.Time) ([]int64, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}

	nodesOf := make([]*redis.StringSliceCmd, len(userIDs))
	_, err := rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for i, id := range userIDs {
			nodesOf[i] = pipe.SMembers(ctx, routeKey(id))
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read routes: %w", err)
	}

	byNode := map[string][]int64{}
	for i, cmd := range nodesOf {
		for _, node := range cmd.Val() {
			byNode[node] = append(byNode[node], userIDs[i])
		}
	}

	alive, err := aliveNodes(ctx, rdb, byNode)
	if err != nil {
		return nil, err
	}

	payload := encode(frame)
	var t int64
	if !createdAt.IsZero() {
		t = createdAt.UnixMicro()
	}
	reached := map[int64]bool{}
	_, err = rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for node, users := range byNode {
			if !alive[node] {
				for _, id := range users {
					pipe.SRem(ctx, routeKey(id), node)
				}
				continue
			}
			envelope, err := json.Marshal(Envelope{Users: users, Frame: payload, CreatedAt: t})
			if err != nil {
				return err
			}
			pipe.Publish(ctx, nodeChannel(node), envelope)
			for _, id := range users {
				reached[id] = true
			}
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("publish: %w", err)
	}

	var offline []int64
	for _, id := range userIDs {
		if !reached[id] {
			offline = append(offline, id)
		}
	}

	return offline, nil
}

func aliveNodes(ctx context.Context, rdb redis.Client, byNode map[string][]int64) (map[string]bool, error) {
	alive := map[string]bool{}
	if len(byNode) == 0 {
		return alive, nil
	}

	nodes := make([]string, 0, len(byNode))
	keys := make([]string, 0, len(byNode))
	for node := range byNode {
		nodes = append(nodes, node)
		keys = append(keys, aliveKey(node))
	}

	values, err := rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, fmt.Errorf("check nodes: %w", err)
	}
	for i, v := range values {
		alive[nodes[i]] = v != nil
	}

	return alive, nil
}

type Presence struct {
	UserID   int64      `json:"user_id"`
	Online   bool       `json:"online"`
	LastSeen *time.Time `json:"last_seen"`
}

// PresenceOf reports whether a user has a connection on a live node, and
// otherwise when they were last connected.
func PresenceOf(ctx context.Context, rdb redis.Client, userID int64) (Presence, error) {
	presence := Presence{UserID: userID}

	nodes, err := rdb.SMembers(ctx, routeKey(userID)).Result()
	if err != nil {
		return presence, err
	}
	byNode := map[string][]int64{}
	for _, node := range nodes {
		byNode[node] = nil
	}
	alive, err := aliveNodes(ctx, rdb, byNode)
	if err != nil {
		return presence, err
	}
	for _, ok := range alive {
		presence.Online = presence.Online || ok
	}
	if presence.Online {
		return presence, nil
	}

	ms, err := rdb.Get(ctx, lastSeenKey(userID)).Int64()
	if err == nil {
		seen := time.UnixMilli(ms).UTC()
		presence.LastSeen = &seen
	}

	return presence, nil
}

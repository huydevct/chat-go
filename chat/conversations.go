package chat

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"go.laravel.com/date"
	"go.laravel.com/db"

	"app/models"
)

// MaxGroupMembers bounds a group's size (the roadmap targets 5,000).
const MaxGroupMembers = 10_000

// CreateDirect returns the 1–1 conversation between two users, creating it on
// first use. direct_key ("<low id>:<high id>") makes the pair unique, so two
// users opening a chat at the same moment still share one conversation.
func CreateDirect(ctx context.Context, userID, otherID int64) (models.Conversation, error) {
	if userID == otherID {
		return models.Conversation{}, ErrSelfConversation
	}
	if err := usersExist(ctx, []int64{otherID}); err != nil {
		return models.Conversation{}, err
	}
	key := fmt.Sprintf("%d:%d", min(userID, otherID), max(userID, otherID))

	return db.TransactionValue(ctx, func(ctx context.Context) (models.Conversation, error) {
		now := date.Now(ctx)
		created, err := db.Select[models.Conversation](ctx, `
			insert into conversations (kind, direct_key, member_count, created_by, created_at, updated_at)
			values (?, ?, 2, ?, ?, ?)
			on conflict (direct_key) do nothing
			returning *`, models.KindDirect, key, userID, now, now)
		if err != nil {
			return models.Conversation{}, err
		}
		if len(created) == 0 {
			return db.SelectOne[models.Conversation](ctx, "select * from conversations where direct_key = ?", key)
		}

		conversation := created[0]
		for _, id := range []int64{userID, otherID} {
			if err := addMember(ctx, conversation.ID, id, models.RoleMember, 0); err != nil {
				return models.Conversation{}, err
			}
		}

		return conversation, nil
	})
}

func CreateGroup(ctx context.Context, creatorID int64, title string, memberIDs []int64) (models.Conversation, error) {
	memberIDs = uniqueWithout(memberIDs, creatorID)
	if len(memberIDs)+1 > MaxGroupMembers {
		return models.Conversation{}, ErrGroupTooLarge
	}
	if err := usersExist(ctx, memberIDs); err != nil {
		return models.Conversation{}, err
	}

	return db.TransactionValue(ctx, func(ctx context.Context) (models.Conversation, error) {
		now := date.Now(ctx)
		conversation, err := db.SelectOne[models.Conversation](ctx, `
			insert into conversations (kind, title, member_count, created_by, created_at, updated_at)
			values (?, ?, ?, ?, ?, ?) returning *`,
			models.KindGroup, title, len(memberIDs)+1, creatorID, now, now)
		if err != nil {
			return conversation, err
		}

		if err := addMember(ctx, conversation.ID, creatorID, models.RoleAdmin, 0); err != nil {
			return conversation, err
		}
		for _, id := range memberIDs {
			if err := addMember(ctx, conversation.ID, id, models.RoleMember, 0); err != nil {
				return conversation, err
			}
		}

		creator, err := userName(ctx, creatorID)
		if err != nil {
			return conversation, err
		}
		message, err := appendSystemMessage(ctx, conversation.ID, fmt.Sprintf("%s created the group %q", creator, title), nil)
		conversation.LastSeq = message.Seq

		return conversation, err
	})
}

// AddMembers adds users to a group. New members see history from the system
// message announcing them onwards (joined_seq), not what came before.
func AddMembers(ctx context.Context, actorID, conversationID int64, userIDs []int64) error {
	if err := usersExist(ctx, userIDs); err != nil {
		return err
	}

	return db.Transaction(ctx, func(ctx context.Context) error {
		conversation, err := lockGroupAsAdmin(ctx, actorID, conversationID)
		if err != nil {
			return err
		}

		var added []int64
		for _, id := range uniqueWithout(userIDs, actorID) {
			isNew, err := upsertMember(ctx, conversationID, id, conversation.LastSeq)
			if err != nil {
				return err
			}
			if isNew {
				added = append(added, id)
			}
		}
		if len(added) == 0 {
			return nil
		}

		count, err := refreshMemberCount(ctx, conversationID)
		if err != nil {
			return err
		}
		if count > MaxGroupMembers {
			return ErrGroupTooLarge
		}

		actor, err := userName(ctx, actorID)
		if err != nil {
			return err
		}
		names, err := userNames(ctx, added)
		if err != nil {
			return err
		}
		_, err = appendSystemMessage(ctx, conversationID, fmt.Sprintf("%s added %s", actor, strings.Join(names, ", ")), nil)

		return err
	})
}

// RemoveMember removes a member from a group. Admins may remove anyone, and
// every member may remove themselves (leave).
func RemoveMember(ctx context.Context, actorID, conversationID, userID int64) error {
	return db.Transaction(ctx, func(ctx context.Context) error {
		if actorID != userID {
			if _, err := lockGroupAsAdmin(ctx, actorID, conversationID); err != nil {
				return err
			}
		} else if _, err := activeMember(ctx, conversationID, userID); err != nil {
			return err
		}

		now := date.Now(ctx)
		result, err := db.Exec(ctx, `
			update conversation_members set left_at = ?, updated_at = ?
			where conversation_id = ? and user_id = ? and left_at is null`, now, now, conversationID, userID)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return ErrUserNotFound
		}
		if _, err := refreshMemberCount(ctx, conversationID); err != nil {
			return err
		}

		removed, err := userName(ctx, userID)
		if err != nil {
			return err
		}
		body := removed + " left"
		if actorID != userID {
			actor, err := userName(ctx, actorID)
			if err != nil {
				return err
			}
			body = fmt.Sprintf("%s removed %s", actor, removed)
		}
		_, err = appendSystemMessage(ctx, conversationID, body, []int64{userID})

		return err
	})
}

// Summary is a conversation as one member sees it.
type Summary struct {
	ID               int64   `json:"id"`
	Kind             string  `json:"kind"`
	Title            *string `json:"title"`
	LastSeq          int64   `json:"last_seq"`
	MemberCount      int     `json:"member_count"`
	Role             string  `json:"role"`
	LastDeliveredSeq int64   `json:"last_delivered_seq"`
	LastReadSeq      int64   `json:"last_read_seq"`
	UnreadCount      int64   `json:"unread_count"`
	UpdatedAt        string  `json:"updated_at"`
}

const summaryQuery = `
	select c.id, c.kind, c.title, c.last_seq, c.member_count, m.role,
		m.last_delivered_seq, m.last_read_seq,
		greatest(c.last_seq - greatest(m.last_read_seq, m.joined_seq), 0) as unread_count,
		to_char(c.updated_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as updated_at
	from conversation_members m join conversations c on c.id = m.conversation_id
	where m.user_id = ? and m.left_at is null`

func ListConversations(ctx context.Context, userID int64) ([]Summary, error) {
	return db.Select[Summary](ctx, summaryQuery+" order by c.updated_at desc, c.id desc", userID)
}

func ShowConversation(ctx context.Context, userID, conversationID int64) (Summary, error) {
	summary, err := db.SelectOne[Summary](ctx, summaryQuery+" and c.id = ?", userID, conversationID)
	if db.IsNotFound(err) {
		return summary, ErrConversationNotFound
	}

	return summary, err
}

type Member struct {
	UserID           int64  `json:"user_id"`
	Name             string `json:"name"`
	Role             string `json:"role"`
	LastDeliveredSeq int64  `json:"last_delivered_seq"`
	LastReadSeq      int64  `json:"last_read_seq"`
}

// Members lists a conversation's members with their receipt watermarks, for
// a member to render "delivered"/"seen" marks.
func Members(ctx context.Context, userID, conversationID int64) ([]Member, error) {
	if _, err := activeMember(ctx, conversationID, userID); err != nil {
		return nil, err
	}

	return db.Select[Member](ctx, `
		select m.user_id, u.name, m.role, m.last_delivered_seq, m.last_read_seq
		from conversation_members m join users u on u.id = m.user_id
		where m.conversation_id = ? and m.left_at is null order by m.user_id`, conversationID)
}

// ActiveMemberIDs is what fan-out delivers to.
func ActiveMemberIDs(ctx context.Context, conversationID int64) ([]int64, error) {
	return db.Select[int64](ctx,
		"select user_id from conversation_members where conversation_id = ? and left_at is null", conversationID)
}

func activeMember(ctx context.Context, conversationID, userID int64) (models.ConversationMember, error) {
	member, err := db.SelectOne[models.ConversationMember](ctx,
		"select * from conversation_members where conversation_id = ? and user_id = ? and left_at is null",
		conversationID, userID)
	if db.IsNotFound(err) {
		return member, ErrConversationNotFound
	}

	return member, err
}

func lockGroupAsAdmin(ctx context.Context, actorID, conversationID int64) (models.Conversation, error) {
	conversation, err := db.SelectOne[models.Conversation](ctx, "select * from conversations where id = ? for update", conversationID)
	if db.IsNotFound(err) {
		return conversation, ErrConversationNotFound
	}
	if err != nil {
		return conversation, err
	}

	member, err := activeMember(ctx, conversationID, actorID)
	if err != nil {
		return conversation, err
	}
	if conversation.Kind != models.KindGroup {
		return conversation, ErrNotGroup
	}
	if member.Role != models.RoleAdmin {
		return conversation, ErrNotAdmin
	}

	return conversation, nil
}

func addMember(ctx context.Context, conversationID, userID int64, role string, joinedSeq int64) error {
	now := date.Now(ctx)
	_, err := db.Exec(ctx, `
		insert into conversation_members (conversation_id, user_id, role, joined_seq, last_delivered_seq, last_read_seq, created_at, updated_at)
		values (?, ?, ?, ?, ?, ?, ?, ?)`, conversationID, userID, role, joinedSeq, joinedSeq, joinedSeq, now, now)

	return err
}

// upsertMember adds a user or brings back one who left, reporting whether
// the user wasn't an active member before.
func upsertMember(ctx context.Context, conversationID, userID, joinedSeq int64) (bool, error) {
	now := date.Now(ctx)
	rows, err := db.Select[int64](ctx, `
		insert into conversation_members (conversation_id, user_id, role, joined_seq, last_delivered_seq, last_read_seq, created_at, updated_at)
		values (?, ?, 'member', ?, ?, ?, ?, ?)
		on conflict (conversation_id, user_id) do update
			set left_at = null, role = 'member', joined_seq = excluded.joined_seq,
				last_delivered_seq = excluded.joined_seq, last_read_seq = excluded.joined_seq, updated_at = excluded.updated_at
			where conversation_members.left_at is not null
		returning user_id`, conversationID, userID, joinedSeq, joinedSeq, joinedSeq, now, now)

	return len(rows) > 0, err
}

func refreshMemberCount(ctx context.Context, conversationID int64) (int, error) {
	return db.SelectOne[int](ctx, `
		update conversations set member_count = (
			select count(*) from conversation_members where conversation_id = ? and left_at is null
		) where id = ? returning member_count`, conversationID, conversationID)
}

func usersExist(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	ids = uniqueWithout(ids, 0)
	count, err := db.SelectOne[int](ctx, "select count(*) from users where id in (?)", db.In(ids))
	if err != nil {
		return err
	}
	if count != len(ids) {
		return ErrUserNotFound
	}

	return nil
}

func userName(ctx context.Context, id int64) (string, error) {
	return db.SelectOne[string](ctx, "select name from users where id = ?", id)
}

func userNames(ctx context.Context, ids []int64) ([]string, error) {
	return db.Select[string](ctx, "select name from users where id in (?) order by id", db.In(ids))
}

func uniqueWithout(ids []int64, exclude int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	out = slices.Compact(out)

	return slices.DeleteFunc(out, func(id int64) bool { return id == exclude || id <= 0 })
}

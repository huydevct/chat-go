package migrations

import (
	"context"
	"fmt"

	"go.laravel.com/db"
)

// messagePartitions is the number of hash partitions of the messages table.
// Changing it later means re-partitioning, see docs/database.md.
const messagePartitions = 16

func createChatTables(ctx context.Context) error {
	statements := []string{
		`create table refresh_tokens (
			id bigserial primary key,
			user_id bigint not null references users(id) on delete cascade,
			token_hash char(64) not null unique,
			expires_at timestamptz not null,
			revoked_at timestamptz,
			created_at timestamptz not null default now()
		)`,
		`create index refresh_tokens_user_id_index on refresh_tokens (user_id)`,

		`create table conversations (
			id bigserial primary key,
			kind varchar(16) not null check (kind in ('direct', 'group')),
			title varchar(255),
			direct_key varchar(64) unique,
			last_seq bigint not null default 0,
			member_count integer not null default 0,
			created_by bigint references users(id) on delete set null,
			created_at timestamptz not null default now(),
			updated_at timestamptz not null default now()
		)`,

		`create table conversation_members (
			conversation_id bigint not null references conversations(id) on delete cascade,
			user_id bigint not null references users(id) on delete cascade,
			role varchar(16) not null default 'member' check (role in ('member', 'admin')),
			joined_seq bigint not null default 0,
			last_delivered_seq bigint not null default 0,
			last_read_seq bigint not null default 0,
			left_at timestamptz,
			created_at timestamptz not null default now(),
			updated_at timestamptz not null default now(),
			primary key (conversation_id, user_id)
		)`,
		`create index conversation_members_user_id_index on conversation_members (user_id) where left_at is null`,

		`create table messages (
			conversation_id bigint not null,
			seq bigint not null,
			sender_id bigint,
			client_msg_id uuid,
			kind varchar(16) not null default 'text' check (kind in ('text', 'system')),
			body text not null,
			created_at timestamptz not null default now(),
			primary key (conversation_id, seq),
			unique (conversation_id, sender_id, client_msg_id)
		) partition by hash (conversation_id)`,

		`create table outbox (
			id bigserial primary key,
			topic varchar(64) not null,
			key varchar(64) not null,
			payload jsonb not null,
			created_at timestamptz not null default now(),
			published_at timestamptz
		)`,
		`create index outbox_unpublished_index on outbox (id) where published_at is null`,

		`create table push_notifications (
			id bigserial primary key,
			user_id bigint not null references users(id) on delete cascade,
			conversation_id bigint not null references conversations(id) on delete cascade,
			unread_count integer not null,
			up_to_seq bigint not null,
			title varchar(255) not null,
			body text not null,
			created_at timestamptz not null default now()
		)`,
		`create index push_notifications_user_id_index on push_notifications (user_id, id)`,
	}

	for i := range messagePartitions {
		statements = append(statements, fmt.Sprintf(
			`create table messages_p%02d partition of messages for values with (modulus %d, remainder %d)`,
			i, messagePartitions, i,
		))
	}

	for _, statement := range statements {
		if _, err := db.Exec(ctx, statement); err != nil {
			return err
		}
	}

	return nil
}

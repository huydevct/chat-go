package feature_test

import (
	"testing"

	"app/chat"
	"app/database/factories"
	"app/tests"
)

func TestDirectConversationsAreSharedByThePair(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)

	first := client.ActingAs(&ada).PostJSON("/api/conversations", map[string]any{"kind": "direct", "user_id": bob.ID}).
		AssertCreated().AssertJSONPath("kind", "direct").AssertJSONPath("member_count", float64(2)).JSON[chat.Summary]()
	second := client.ActingAs(&bob).PostJSON("/api/conversations", map[string]any{"kind": "direct", "user_id": ada.ID}).
		AssertCreated().JSON[chat.Summary]()

	if first.ID != second.ID {
		t.Fatalf("got conversations %d and %d, want one", first.ID, second.ID)
	}
}

func TestNobodyStartsAConversationWithThemselves(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)

	client.ActingAs(&ada).PostJSON("/api/conversations", map[string]any{"kind": "direct", "user_id": ada.ID}).AssertStatus(422)
}

func TestGroupsStartWithASystemMessage(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)

	group := client.ActingAs(&ada).PostJSON("/api/conversations", map[string]any{
		"kind": "group", "title": "Team", "member_ids": []int64{bob.ID},
	}).AssertCreated().AssertJSONPath("role", "admin").JSON[chat.Summary]()

	client.ActingAs(&bob).GetJSON(messagesURL(group.ID, "?after_seq=0")).AssertOK().
		AssertJSONCount("messages", 1).
		AssertJSONPath("messages.0.kind", "system").
		AssertJSONPath("messages.0.seq", float64(1))
}

func TestOutsidersCannotSeeAConversation(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	eve := client.Create(factories.User)
	conversation, err := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}

	client.ActingAs(&eve).GetJSON(conversationURL(conversation.ID)).AssertNotFound()
	client.ActingAs(&eve).GetJSON(messagesURL(conversation.ID, "")).AssertNotFound()
	client.ActingAs(&eve).PostJSON(messagesURL(conversation.ID, ""), map[string]string{
		"client_msg_id": "0193b3f4-0000-7000-8000-000000000001", "body": "hi",
	}).AssertNotFound()
}

func TestConversationsListUnreadCounts(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	conversation, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	for range 3 {
		send(t, client, conversation.ID, ada.ID, "hi")
	}

	client.ActingAs(&bob).GetJSON("/api/conversations").AssertOK().
		AssertJSONPath("conversations.0.id", float64(conversation.ID)).
		AssertJSONPath("conversations.0.unread_count", float64(3))

	client.ActingAs(&bob).PutJSON(conversationURL(conversation.ID)+"/read", map[string]int64{"seq": 2}).AssertOK().
		AssertJSONPath("last_read_seq", float64(2))

	client.ActingAs(&bob).GetJSON("/api/conversations").AssertJSONPath("conversations.0.unread_count", float64(1))
}

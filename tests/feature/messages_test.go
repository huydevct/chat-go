package feature_test

import (
	"fmt"
	"testing"
	"uuid"

	"go.laravel.com/db"
	"go.laravel.com/laraveltest"

	"app/chat"
	"app/database/factories"
	"app/models"
	"app/tests"
)

func conversationURL(id int64) string { return fmt.Sprintf("/api/conversations/%d", id) }
func messagesURL(id int64, query string) string {
	return fmt.Sprintf("/api/conversations/%d/messages%s", id, query)
}

func send(t *testing.T, client *laraveltest.Client, conversationID, senderID int64, body string) models.Message {
	t.Helper()
	sent, err := chat.SendMessage(client.Context(), chat.Send{
		ConversationID: conversationID, SenderID: senderID, ClientMsgID: uuid.NewV7().String(), Body: body,
	})
	if err != nil {
		t.Fatal(err)
	}

	return sent.Message
}

func TestSendingGivesMessagesConsecutiveSeqs(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	conversation, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)

	for i, body := range []string{"one", "two", "three"} {
		client.ActingAs(&ada).PostJSON(messagesURL(conversation.ID, ""), map[string]string{
			"client_msg_id": uuid.NewV7().String(), "body": body,
		}).AssertCreated().AssertJSONPath("message.seq", float64(i+1)).AssertJSONPath("duplicate", false)
	}

	client.AssertDatabaseHas("conversations", db.Values{"id": conversation.ID, "last_seq": 3})
	client.AssertDatabaseCount("outbox", 3)
}

func TestAReplayedClientMsgIDStoresOneMessage(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	conversation, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	payload := map[string]string{"client_msg_id": uuid.NewV7().String(), "body": "once"}

	client.ActingAs(&ada).PostJSON(messagesURL(conversation.ID, ""), payload).AssertCreated()
	client.ActingAs(&ada).PostJSON(messagesURL(conversation.ID, ""), payload).AssertOK().
		AssertJSONPath("duplicate", true).AssertJSONPath("message.seq", float64(1))
	client.ActingAs(&ada).PostJSON(messagesURL(conversation.ID, ""), payload).AssertOK()

	client.AssertDatabaseHas("conversations", db.Values{"id": conversation.ID, "last_seq": 1})
	client.AssertDatabaseCount("outbox", 1)
}

func TestTheSameClientMsgIDFromAnotherSenderIsAnotherMessage(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	conversation, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	payload := map[string]string{"client_msg_id": uuid.NewV7().String(), "body": "same id"}

	client.ActingAs(&ada).PostJSON(messagesURL(conversation.ID, ""), payload).AssertCreated()
	client.ActingAs(&bob).PostJSON(messagesURL(conversation.ID, ""), payload).AssertCreated().AssertJSONPath("message.seq", float64(2))
}

func TestMessagesAreValidated(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	conversation, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	url := messagesURL(conversation.ID, "")

	client.ActingAs(&ada).PostJSON(url, map[string]string{"client_msg_id": "nope", "body": "hi"}).AssertStatus(422)
	client.ActingAs(&ada).PostJSON(url, map[string]string{"client_msg_id": uuid.NewV7().String(), "body": ""}).AssertStatus(422)

	if _, err := chat.SendMessage(client.Context(), chat.Send{
		ConversationID: conversation.ID, SenderID: ada.ID, ClientMsgID: uuid.NewV7().String(), Body: string(make([]byte, chat.MaxBodyBytes+1)),
	}); err != chat.ErrBodyTooLarge {
		t.Fatalf("err = %v, want ErrBodyTooLarge", err)
	}
}

func TestClientsSyncAfterASeq(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	conversation, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	for i := range 5 {
		send(t, client, conversation.ID, ada.ID, fmt.Sprintf("m%d", i))
	}

	client.ActingAs(&bob).GetJSON(messagesURL(conversation.ID, "?after_seq=2&limit=2")).AssertOK().
		AssertJSONCount("messages", 2).
		AssertJSONPath("messages.0.seq", float64(3)).
		AssertJSONPath("messages.1.seq", float64(4)).
		AssertJSONPath("has_more", true)

	client.ActingAs(&bob).GetJSON(messagesURL(conversation.ID, "?before_seq=3")).AssertOK().
		AssertJSONCount("messages", 2).
		AssertJSONPath("messages.0.seq", float64(1)).
		AssertJSONPath("has_more", false)
}

func TestSyncReturnsOnlyConversationsWithNewMessages(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	cara := client.Create(factories.User)
	quiet, _ := chat.CreateDirect(client.Context(), bob.ID, cara.ID)
	busy, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	send(t, client, quiet.ID, cara.ID, "old")
	send(t, client, busy.ID, ada.ID, "a")
	send(t, client, busy.ID, ada.ID, "b")

	client.ActingAs(&bob).PostJSON("/api/sync", map[string]any{
		"cursors": map[string]int64{fmt.Sprint(quiet.ID): 1, fmt.Sprint(busy.ID): 1},
	}).AssertOK().
		AssertJSONCount("deltas", 1).
		AssertJSONPath("deltas.0.conversation_id", float64(busy.ID)).
		AssertJSONPath("deltas.0.messages.0.body", "b")
}

func TestReceiptWatermarksOnlyMoveForward(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	conversation, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)
	for range 3 {
		send(t, client, conversation.ID, ada.ID, "x")
	}
	ctx := client.Context()

	if w, changed, _ := chat.MarkDelivered(ctx, bob.ID, conversation.ID, 2); !changed || w.LastDeliveredSeq != 2 {
		t.Fatalf("delivered: %+v changed=%v", w, changed)
	}
	if _, changed, _ := chat.MarkDelivered(ctx, bob.ID, conversation.ID, 1); changed {
		t.Fatal("delivered watermark moved backwards")
	}
	if w, _, _ := chat.MarkRead(ctx, bob.ID, conversation.ID, 99); w.LastReadSeq != 3 || w.LastDeliveredSeq != 3 {
		t.Fatalf("read past the end: %+v", w)
	}
}

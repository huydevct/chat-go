package feature_test

import (
	"fmt"
	"testing"

	"app/chat"
	"app/database/factories"
	"app/tests"
)

func TestAdminsAddMembersWhoSeeHistoryFromTheirJoin(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	cara := client.Create(factories.User)
	group, _ := chat.CreateGroup(client.Context(), ada.ID, "Team", []int64{bob.ID})
	send(t, client, group.ID, bob.ID, "before cara")

	client.ActingAs(&ada).PostJSON(conversationURL(group.ID)+"/members", map[string]any{"user_ids": []int64{cara.ID}}).
		AssertOK().AssertJSONCount("members", 3)

	client.ActingAs(&cara).GetJSON(messagesURL(group.ID, "?after_seq=0")).AssertOK().
		AssertJSONCount("messages", 1).
		AssertJSONPath("messages.0.kind", "system").
		AssertJSONPathWhere("messages.0.body", func(body string) bool { return body == fmt.Sprintf("%s added %s", ada.Name, cara.Name) })
}

func TestOnlyAdminsChangeMembers(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	cara := client.Create(factories.User)
	group, _ := chat.CreateGroup(client.Context(), ada.ID, "Team", []int64{bob.ID, cara.ID})

	client.ActingAs(&bob).PostJSON(conversationURL(group.ID)+"/members", map[string]any{"user_ids": []int64{cara.ID}}).AssertForbidden()
	client.ActingAs(&bob).DeleteJSON(fmt.Sprintf("%s/members/%d", conversationURL(group.ID), cara.ID)).AssertForbidden()
	client.ActingAs(&ada).DeleteJSON(fmt.Sprintf("%s/members/%d", conversationURL(group.ID), cara.ID)).AssertNoContent()

	client.ActingAs(&cara).GetJSON(messagesURL(group.ID, "")).AssertNotFound()
}

func TestMembersMayLeave(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	group, _ := chat.CreateGroup(client.Context(), ada.ID, "Team", []int64{bob.ID})

	client.ActingAs(&bob).DeleteJSON(fmt.Sprintf("%s/members/%d", conversationURL(group.ID), bob.ID)).AssertNoContent()

	client.ActingAs(&ada).GetJSON(conversationURL(group.ID)).AssertJSONPath("member_count", float64(1))
	client.ActingAs(&ada).GetJSON(messagesURL(group.ID, "?after_seq=1")).AssertJSONPathWhere("messages.0.body",
		func(body string) bool { return body == bob.Name+" left" })
}

func TestDirectConversationsHaveFixedMembers(t *testing.T) {
	client := tests.New(t)
	ada := client.Create(factories.User)
	bob := client.Create(factories.User)
	cara := client.Create(factories.User)
	direct, _ := chat.CreateDirect(client.Context(), ada.ID, bob.ID)

	client.ActingAs(&ada).PostJSON(conversationURL(direct.ID)+"/members", map[string]any{"user_ids": []int64{cara.ID}}).AssertStatus(422)
}

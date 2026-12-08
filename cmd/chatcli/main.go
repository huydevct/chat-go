// Command chatcli is a terminal client for chat-go, for demos and manual
// testing. It keeps one profile per user in ~/.chatcli/<profile>.json.
//
//	chatcli -profile ada register "Ada" ada@example.com secret123
//	chatcli -profile ada dm 2                 # open a 1–1 with user 2
//	chatcli -profile ada group "Team" 2 3     # create a group
//	chatcli -profile ada list
//	chatcli -profile ada chat 1               # interactive: type to send
//	chatcli -fallback http://127.0.0.1:8101 -profile ada chat 1   # fail over to node B
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"app/chatclient"
)

type profile struct {
	Server  string            `json:"server"`
	Token   string            `json:"token"`
	User    chatclient.User   `json:"user"`
	Cursors map[int64]int64   `json:"cursors"`
	Extra   map[string]string `json:"extra,omitempty"`
}

func main() {
	server := flag.String("server", envOr("CHAT_SERVER", "http://127.0.0.1:8100"), "chat-go base URL")
	name := flag.String("profile", envOr("CHAT_PROFILE", "default"), "profile name")
	fallback := flag.String("fallback", envOr("CHAT_FALLBACK", ""), "comma-separated gateways to reconnect to when -server is down (no load balancer locally)")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		usage()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	p := load(*name)
	if p.Server == "" || flag.Lookup("server").Value.String() != flag.Lookup("server").DefValue {
		p.Server = *server
	}
	client := chatclient.New(p.Server)
	client.Token, client.User = p.Token, p.User
	for _, url := range strings.Split(*fallback, ",") {
		if url = strings.TrimSpace(url); url != "" {
			client.Endpoints = append(client.Endpoints, url)
		}
	}

	var err error
	switch args[0] {
	case "register":
		need(args, 4)
		err = client.Register(ctx, args[1], args[2], args[3])
	case "login":
		need(args, 3)
		err = client.Login(ctx, args[1], args[2])
	case "dm":
		need(args, 2)
		var c chatclient.Conversation
		c, err = client.Direct(ctx, atoi(args[1]))
		fmt.Printf("conversation %d\n", c.ID)
	case "group":
		need(args, 2)
		var ids []int64
		for _, a := range args[2:] {
			ids = append(ids, atoi(a))
		}
		var c chatclient.Conversation
		c, err = client.Group(ctx, args[1], ids)
		fmt.Printf("conversation %d\n", c.ID)
	case "list":
		var list []chatclient.Conversation
		list, err = client.Conversations(ctx)
		for _, c := range list {
			title := c.Kind
			if c.Title != nil {
				title = *c.Title
			}
			fmt.Printf("#%-5d %-20s last_seq=%-6d unread=%d\n", c.ID, title, c.LastSeq, c.UnreadCount)
		}
	case "chat":
		need(args, 2)
		err = chat(ctx, client, &p, atoi(args[1]))
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	p.Token, p.User = client.Token, client.User
	save(*name, p)
	if args[0] == "register" || args[0] == "login" {
		fmt.Printf("signed in as %s (user %d)\n", client.User.Name, client.User.ID)
	}
}

func chat(ctx context.Context, client *chatclient.Client, p *profile, conversationID int64) error {
	if p.Cursors == nil {
		p.Cursors = map[int64]int64{}
	}
	session := client.Open(ctx, chatclient.Options{Cursors: map[int64]int64{conversationID: p.Cursors[conversationID]}})
	defer session.Close()

	go func() {
		for e := range session.Events() {
			switch e.Kind {
			case chatclient.Connected:
				fmt.Printf("· connected to gateway %s\n", e.Node)
			case chatclient.Disconnected:
				fmt.Println("· disconnected, reconnecting…")
			case chatclient.Delivered:
				m := e.Message
				if m.ConversationID != conversationID {
					continue
				}
				p.Cursors[conversationID] = m.Seq
				who := "system"
				if m.SenderID != nil {
					who = "user " + strconv.FormatInt(*m.SenderID, 10)
					if *m.SenderID == client.User.ID {
						who = "me"
					}
				}
				fmt.Printf("[%s #%d] %s: %s\n", m.CreatedAt.Local().Format(time.TimeOnly), m.Seq, who, m.Body)
				_ = session.Read(ctx, conversationID, m.Seq)
			case chatclient.Typing:
				if e.Frame.ConversationID == conversationID {
					fmt.Printf("· user %d is typing…\n", e.Frame.UserID)
				}
			case chatclient.Receipt:
				r := e.Frame.Receipt
				if r != nil && r.UserID != client.User.ID {
					fmt.Printf("· user %d delivered≤%d read≤%d\n", r.UserID, r.LastDeliveredSeq, r.LastReadSeq)
				}
			case chatclient.ServerError:
				fmt.Printf("· error %s: %s\n", e.Frame.Code, e.Frame.Error)
			}
		}
	}()

	if err := session.WaitConnected(ctx); err != nil {
		return err
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		if lines.Text() == "" {
			continue
		}
		if _, err := session.Send(ctx, conversationID, lines.Text()); err != nil {
			fmt.Println("· send failed:", err)
		}
	}

	return nil
}

func path(name string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".chatcli", name+".json")
}

func load(name string) profile {
	var p profile
	if data, err := os.ReadFile(path(name)); err == nil {
		_ = json.Unmarshal(data, &p)
	}
	return p
}

func save(name string, p profile) {
	_ = os.MkdirAll(filepath.Dir(path(name)), 0o700)
	data, _ := json.MarshalIndent(p, "", "  ")
	_ = os.WriteFile(path(name), data, 0o600)
}

func need(args []string, n int) {
	if len(args) < n {
		usage()
	}
}

func atoi(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		fmt.Fprintln(os.Stderr, "not a number:", s)
		os.Exit(2)
	}
	return n
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: chatcli [-server URL] [-profile NAME] <command>
  register NAME EMAIL PASSWORD
  login EMAIL PASSWORD
  dm USER_ID
  group TITLE USER_ID...
  list
  chat CONVERSATION_ID`)
	os.Exit(2)
}

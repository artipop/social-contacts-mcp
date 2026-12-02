package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/artipop/social-contacts-skill/tg"
)

// connectMCP runs the MCP server of h's app in memory and returns the agent's
// side. elicit, when set, is the user answering the server's questions.
func connectMCP(t *testing.T, h *harness, elicit func() string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := newMCPServer(h.app, browserFlags{})
	clientSide, serverSide := mcp.NewInMemoryTransports()
	go func() { _ = m.server().Run(ctx, skillsTransport{serverSide}) }()
	var opts *mcp.ClientOptions
	if elicit != nil {
		opts = &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: elicit()}, nil
		}}
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, opts).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(); cancel(); m.close() })
	return session
}

func callMCP(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out, res.IsError
}

func waitJob(t *testing.T, s *mcp.ClientSession, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := callMCP(t, s, "job_status", map[string]any{"job_id": id})
		if got["state"] == "finished" {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("задача не закончилась")
	return nil
}

func TestOneBrowserConnectionForTheSession(t *testing.T) {
	h := newHarness(t)
	h.telegram.results["https://t.me/a"] = tg.Result{Channel: "a", Status: "ok",
		Members: []tg.Member{{Name: "Иван"}}, Total: 1}
	s := connectMCP(t, h, nil)

	if got, isErr := callMCP(t, s, "status", map[string]any{"network": "telegram"}); isErr || got["status"] != "ok" {
		t.Fatalf("status: %v", got)
	}
	out := filepath.Join(t.TempDir(), "tg.jsonl")
	started, isErr := callMCP(t, s, "tg_members", map[string]any{"link": "https://t.me/a", "out": out})
	if isErr || started["status"] != "started" {
		t.Fatalf("сбор не начался: %v", started)
	}
	done := waitJob(t, s, started["job_id"].(string))
	if done["status"] != "ok" || done["summary"].(map[string]any)["found"] != float64(1) {
		t.Fatalf("итог: %v", done)
	}
	if h.browser.connects != 1 || h.browser.closed {
		t.Fatalf("подключений к браузеру %d, закрыт %v", h.browser.connects, h.browser.closed)
	}
}

func TestTheUserIsAskedToLogInMidCall(t *testing.T) {
	h := newHarness(t)
	h.openErr = tg.ErrNotLoggedIn
	asked := 0
	s := connectMCP(t, h, func() string {
		asked++
		h.openErr = nil // the user logged in
		return "accept"
	})
	got, isErr := callMCP(t, s, "status", map[string]any{"network": "telegram"})
	if isErr || got["status"] != "ok" || asked != 1 {
		t.Fatalf("status %v, спросили %d раз", got, asked)
	}
	if len(h.browser.activated) != 1 {
		t.Fatalf("вкладку входа не открыли: %v", h.browser.activated)
	}
}

func TestWithoutElicitationALoginIsATypedError(t *testing.T) {
	h := newHarness(t)
	h.openErr = tg.ErrNotLoggedIn
	s := connectMCP(t, h, nil)
	got, isErr := callMCP(t, s, "tg_members", map[string]any{"link": "https://t.me/a",
		"out": filepath.Join(t.TempDir(), "tg.jsonl")})
	if !isErr || got["status"] != "not_logged_in" {
		t.Fatalf("без входа: %v", got)
	}
}

func TestBadCollectionArguments(t *testing.T) {
	s := connectMCP(t, newHarness(t), nil)
	// out is required by the schema: the SDK turns the call away.
	if res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "tg_members",
		Arguments: map[string]any{"link": "https://t.me/a"}}); err == nil && !res.IsError {
		t.Error("сбор без out принят")
	}
	for _, args := range []map[string]any{
		{"input": "-", "out": "x.jsonl"},
		{"link": "https://t.me/a", "input": "f.csv", "out": "x.jsonl"},
	} {
		if got, isErr := callMCP(t, s, "tg_members", args); !isErr || got["status"] != "bad_arguments" {
			t.Errorf("%v: %v", args, got)
		}
	}
}

func TestOneCollectionPerNetwork(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	h.telegram.during = func(string) { <-release }
	s := connectMCP(t, h, nil)
	dir := t.TempDir()
	first, _ := callMCP(t, s, "tg_members", map[string]any{"link": "https://t.me/a", "out": filepath.Join(dir, "1.jsonl")})
	second, isErr := callMCP(t, s, "tg_members", map[string]any{"link": "https://t.me/b", "out": filepath.Join(dir, "2.jsonl")})
	close(release)
	if !isErr || second["status"] != "busy" {
		t.Fatalf("второй сбор Telegram: %v", second)
	}
	waitJob(t, s, first["job_id"].(string))
}

func TestTheSkillIsServed(t *testing.T) {
	s := connectMCP(t, newHarness(t), nil)
	res, err := s.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: skillURI})
	if err != nil || !strings.HasPrefix(res.Contents[0].Text, "---\nname: social-contacts\n") {
		t.Fatalf("скилл: %v %v", res, err)
	}
	if ext := s.InitializeResult().Capabilities.Extensions; ext == nil || ext[skillsExtension] == nil {
		t.Fatalf("расширение Skills не объявлено: %v", ext)
	}

	id, _ := jsonrpc.MakeID(float64(1))
	list := answerSkills(&jsonrpc.Request{ID: id, Method: "skills/list"})
	var got struct {
		Skills []struct {
			URI         string            `json:"uri"`
			Frontmatter map[string]string `json:"frontmatter"`
		} `json:"skills"`
	}
	if err := json.Unmarshal(list.Result, &got); err != nil || len(got.Skills) != 1 ||
		got.Skills[0].URI != skillURI || got.Skills[0].Frontmatter["name"] != "social-contacts" {
		t.Fatalf("skills/list: %s %v", list.Result, err)
	}
	params, _ := json.Marshal(map[string]string{"uri": "skill://other/SKILL.md"})
	if res := answerSkills(&jsonrpc.Request{ID: id, Method: "skills/get", Params: params}); res.Error == nil {
		t.Fatal("чужой скилл отдан")
	}
}

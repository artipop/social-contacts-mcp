package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The skill of the MCP server, served by the server itself over the MCP Skills
// extension (io.modelcontextprotocol/skills): skills/list and skills/get name
// it, resources/read serves the file. It is static on purpose: it says how to
// use the tools, which does not change within a session; what does (browser,
// login, progress) the tools report. skill/SKILL.md is the CLI's skill, for
// the folder install.
//
//go:embed mcpskill.md
var mcpSkill string

const (
	skillsExtension = "io.modelcontextprotocol/skills"
	skillURI        = "skill://social-contacts/SKILL.md"
	// skillTTL: the text changes only with a release.
	skillTTL = 3_600_000
)

// skillEntry is the skill as skills/list and skills/get describe it.
func skillEntry() map[string]any {
	sum := sha256.Sum256([]byte(mcpSkill))
	return map[string]any{
		"uri":         skillURI,
		"frontmatter": frontmatter(mcpSkill),
		"resources": []map[string]any{{
			"uri": skillURI, "digest": "sha256:" + hex.EncodeToString(sum[:]), "size": len(mcpSkill),
		}},
	}
}

// frontmatter reads the skill's `key: value` header lines.
func frontmatter(text string) map[string]string {
	fields := map[string]string{}
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || lines[0] != "---" {
		return fields
	}
	for _, line := range lines[1:] {
		if line == "---" {
			break
		}
		if key, value, ok := strings.Cut(line, ":"); ok {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return fields
}

// skillsTransport answers skills/list and skills/get itself: the Go SDK turns
// away methods it does not know before any handler sees them, and these two
// belong to an extension it does not implement. Everything else passes through.
type skillsTransport struct{ mcp.Transport }

func (t skillsTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &skillsConn{Connection: conn}, nil
}

type skillsConn struct{ mcp.Connection }

func (c *skillsConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		msg, err := c.Connection.Read(ctx)
		if err != nil {
			return nil, err
		}
		req, ok := msg.(*jsonrpc.Request)
		if !ok || !req.IsCall() || (req.Method != "skills/list" && req.Method != "skills/get") {
			return msg, nil
		}
		if err := c.Connection.Write(ctx, answerSkills(req)); err != nil {
			return nil, err
		}
	}
}

func answerSkills(req *jsonrpc.Request) *jsonrpc.Response {
	cached := func(key string, v any) *jsonrpc.Response {
		body, _ := json.Marshal(map[string]any{key: v, "resultType": "complete", "ttlMs": skillTTL, "cacheScope": "public"})
		return &jsonrpc.Response{ID: req.ID, Result: body}
	}
	if req.Method == "skills/list" {
		return cached("skills", []any{skillEntry()})
	}
	var params struct {
		URI string `json:"uri"`
	}
	_ = json.Unmarshal(req.Params, &params)
	if params.URI != skillURI {
		return &jsonrpc.Response{ID: req.ID, Error: &jsonrpc.Error{Code: -32602, Message: "Unknown skill: " + params.URI}}
	}
	return cached("skill", skillEntry())
}

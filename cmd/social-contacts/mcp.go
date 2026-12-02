package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// `social-contacts mcp` is the same collectors as a stdio MCP server, the way
// the skill is meant to be used now (issue #1): the agent calls tools instead
// of running commands.
//
//   - One browser connection for the whole session, made at the first tool
//     that needs the browser: the browser asks the user to allow every new
//     connection, so it asks once per session instead of once per command, and
//     not at all in a session that never touches Telegram or Instagram.
//   - Long collections run as jobs: the tool starts one and returns its id,
//     job_status reports progress and the outcome, job_cancel stops it. The
//     MCP Tasks extension would do this in the protocol, but the Go SDK has no
//     Tasks yet; a job works in every client.
//   - A missing login or an unreachable browser is asked of the user in the
//     middle of the call (elicitation) when the client can, and returned as a
//     typed error otherwise.
//   - The instructions come from this binary: skill://social-contacts/SKILL.md
//     over the Skills extension (mcpskill.go), and their gist in the server's
//     instructions for clients without it.
//
// The tools run the CLI's own commands, so the two cannot drift apart; what a
// command prints on stdout and stderr becomes the tool's result.

func (a *app) serveMCP(ctx context.Context, args []string) int {
	fs := a.flagSet("mcp", `social-contacts mcp [флаги]

MCP-сервер на stdio для ИИ-агента: те же сборщики как инструменты. Подключение
к браузеру одно на сеанс и открывается при первом инструменте, которому оно
нужно. Например: claude mcp add social-contacts -- /путь/к/social-contacts mcp`)
	var bf browserFlags
	bf.register(fs, a.getenv)
	if _, code := a.parse(fs, args); code >= 0 {
		return code
	}
	srv := newMCPServer(a, bf)
	defer srv.close()
	err := srv.server().Run(ctx, skillsTransport{&mcp.IOTransport{
		Reader: io.NopCloser(a.stdin), Writer: nopWriteCloser{a.stdout},
	}})
	if err != nil && !sessionEnded(err) {
		fmt.Fprintf(a.stderr, "mcp: %v\n", err)
		return exitError
	}
	return exitOK
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// sessionEnded is the agent closing stdio, which is how a session ends.
func sessionEnded(err error) bool {
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrClosedPipe),
		errors.Is(err, context.Canceled), errors.Is(err, mcp.ErrConnectionClosed):
		return true
	}
	text := err.Error()
	return strings.Contains(text, "server is closing") || strings.Contains(text, "connection closed")
}

// mcpServer is one session's state: the browser connection and the jobs.
type mcpServer struct {
	base    *app
	browser *sharedBrowser

	mu   sync.Mutex
	jobs map[string]*job
}

func newMCPServer(a *app, bf browserFlags) *mcpServer {
	return &mcpServer{base: a, browser: &sharedBrowser{connect: a.connect, opts: bf}, jobs: map[string]*job{}}
}

func (m *mcpServer) close() {
	m.mu.Lock()
	for _, j := range m.jobs {
		j.cancel()
	}
	m.mu.Unlock()
	m.browser.close()
}

// command runs one CLI command with this session's browser, capturing what it
// prints. stdin is empty: it carries the protocol.
func (m *mcpServer) command(ctx context.Context, stderr io.Writer, args ...string) (int, string) {
	var out bytes.Buffer
	c := *m.base
	c.stdin, c.stdout, c.stderr = strings.NewReader(""), &out, stderr
	c.connect = m.browser.get
	return c.run(ctx, args), out.String()
}

// ---------- browser ----------

// sharedBrowser is the session's one browser connection, made when first
// asked for and made again only once it is lost. Commands get it wrapped so
// that their Close leaves it open.
type sharedBrowser struct {
	connect func(ctx context.Context, opts browserFlags, onAwaiting func()) (session, error)
	opts    browserFlags

	mu sync.Mutex
	s  session
}

// alive is a session that can say it lost its connection.
type alive interface{ Err() error }

func (b *sharedBrowser) get(ctx context.Context, _ browserFlags, onAwaiting func()) (session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s != nil {
		if s, ok := b.s.(alive); !ok || s.Err() == nil {
			return kept{b.s}, nil
		}
		_ = b.s.Close()
		b.s = nil
	}
	s, err := b.connect(ctx, b.opts, onAwaiting)
	if err != nil {
		return nil, err
	}
	b.s = s
	return kept{s}, nil
}

func (b *sharedBrowser) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s != nil {
		_ = b.s.Close()
		b.s = nil
	}
}

// kept is the shared connection as a command sees it: closing it is a no-op.
type kept struct{ session }

func (kept) Close() error { return nil }

func (s cdpSession) Err() error { return s.Browser.Conn().Err() }

// ---------- results ----------

// errorKinds names the exit codes for the agent, as the skill's table does.
var errorKinds = map[int]string{
	exitError:       "error",
	exitUsage:       "bad_arguments",
	exitBrowser:     "browser_unavailable",
	exitLogin:       "not_logged_in",
	exitBlocked:     "partly_blocked",
	exitNotFound:    "not_found",
	exitInterrupted: "interrupted",
}

func kind(code int) string {
	if code == exitOK {
		return "ok"
	}
	if k, ok := errorKinds[code]; ok {
		return k
	}
	return "error"
}

func jsonResult(v any, isError bool) *mcp.CallToolResult {
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		body = []byte(fmt.Sprintf(`{"status":"error","message":%q}`, err.Error()))
	}
	return &mcp.CallToolResult{IsError: isError, Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}
}

func failure(status, message string) *mcp.CallToolResult {
	return jsonResult(map[string]any{"status": status, "message": message}, true)
}

// messages is what a command said on stderr, minus blank lines.
func messages(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// ---------- status and login ----------

type statusInput struct {
	Network string `json:"network,omitempty" jsonschema:"telegram, instagram, vk (токен VK) или vk-web (вход в VK для vk_search); пусто — telegram и instagram"`
}

type networkInput struct {
	Network string `json:"network" jsonschema:"telegram, instagram или vk"`
}

// check runs status for a network and, when the browser is unreachable or the
// user is logged out and the client can ask the user, asks them to fix it and
// checks again. Returns the exit code, the report and what was said.
func (m *mcpServer) check(ctx context.Context, ss *mcp.ServerSession, network string) (int, any, []string) {
	for attempt := 0; ; attempt++ {
		var stderr bytes.Buffer
		args := []string{"status"}
		if network != "" {
			args = append(args, network)
		}
		code, out := m.command(ctx, &stderr, args...)
		var report any
		_ = json.Unmarshal([]byte(out), &report)
		said := messages(stderr.String())
		if (code != exitBrowser && code != exitLogin) || attempt >= 2 || !canAsk(ss) {
			return code, report, said
		}
		message := askBrowser
		if code == exitLogin {
			if network == "vk" {
				return code, report, said // a token is set where the server starts, not in a dialog
			}
			site := map[string]string{"telegram": "telegram", "instagram": "instagram", "vk-web": "vk",
				"": loggedOutSite(report)}[network]
			_, _ = m.command(ctx, io.Discard, "open", site)
			message = fmt.Sprintf(askLogin, siteName(site))
		}
		res, err := ss.Elicit(ctx, &mcp.ElicitParams{Message: message,
			RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}}})
		if err != nil || res.Action != "accept" {
			return code, report, said
		}
	}
}

const askBrowser = "Нужен доступ к вашему Chrome (144 или новее). Откройте в нём chrome://inspect/#remote-debugging " +
	"и включите удалённую отладку. Когда Chrome спросит, разрешить ли подключение, нажмите «Разрешить». " +
	"Затем нажмите «Готово» здесь."

const askLogin = "Войдите в %s во вкладке, которая открылась в Chrome, затем нажмите «Готово»."

func canAsk(ss *mcp.ServerSession) bool {
	if ss == nil {
		return false
	}
	p := ss.InitializeParams()
	return p != nil && p.Capabilities != nil && p.Capabilities.Elicitation != nil
}

// loggedOutSite is the first network of a status report that needs a login.
func loggedOutSite(report any) string {
	r, _ := report.(map[string]any)
	for _, site := range []string{"telegram", "instagram"} {
		if s, ok := r[site].(map[string]any); ok && s["logged_in"] != true {
			return site
		}
	}
	return "telegram"
}

func siteName(site string) string {
	return map[string]string{"telegram": "Telegram", "instagram": "Instagram", "vk": "VK"}[site]
}

// ---------- jobs ----------

// job is a collection running in the background of the session.
type job struct {
	id      string
	command string
	key     string // what may run only once at a time: the browser tab or the VK key
	out     string
	decode  decodeLine
	started time.Time
	cancel  context.CancelFunc

	mu       sync.Mutex
	progress []string
	code     int
	done     bool
	finished time.Time
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, line := range messages(string(p)) {
		j.progress = append(j.progress, line)
	}
	if len(j.progress) > 200 {
		j.progress = j.progress[len(j.progress)-200:]
	}
	return len(p), nil
}

func (j *job) report() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	last := j.progress
	if len(last) > 20 {
		last = last[len(last)-20:]
	}
	out := map[string]any{
		"job_id": j.id, "command": j.command, "out": j.out,
		"started": j.started.Format(time.RFC3339), "progress": orEmpty(last),
	}
	if !j.done {
		out["state"] = "running"
	} else {
		out["state"] = "finished"
		out["status"] = kind(j.code)
		out["finished"] = j.finished.Format(time.RFC3339)
	}
	if summary, err := summarize(j.out, j.decode); err == nil {
		out["summary"] = summary
	}
	return out
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// summarize counts the sources of an output file by what their last line came
// to (found, not_found, blocked, needs_login, invalid, failed).
func summarize(path string, decode decodeLine) (map[string]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	last := map[string]string{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		source, rec, err := decode(line)
		if err != nil || source == "" {
			continue
		}
		last[source] = string(rec.Outcome())
	}
	counts := map[string]int{}
	for _, outcome := range last {
		counts[outcome]++
	}
	return counts, nil
}

func newID() string {
	raw := make([]byte, 4)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

// collection is what a collecting tool needs to start its command.
type collection struct {
	command string
	key     string
	network string // checked first with status; empty for none
	decode  decodeLine
}

func (m *mcpServer) start(ctx context.Context, ss *mcp.ServerSession, c collection, out string, args []string) *mcp.CallToolResult {
	out = strings.TrimSpace(out)
	if out == "" {
		return failure("bad_arguments", "передай out — путь к JSONL-файлу результатов: повторный запуск с тем же out продолжит с места остановки")
	}
	m.mu.Lock()
	for _, j := range m.jobs {
		j.mu.Lock()
		busy := !j.done && (j.key == c.key || j.out == out)
		j.mu.Unlock()
		if busy {
			m.mu.Unlock()
			return failure("busy", fmt.Sprintf("уже идёт %s (job_id %s): дождись его или останови job_cancel", j.command, j.id))
		}
	}
	m.mu.Unlock()

	if c.network != "" {
		code, report, said := m.check(ctx, ss, c.network)
		if code != exitOK {
			return jsonResult(map[string]any{"status": kind(code), "report": report, "messages": orEmpty(said)}, true)
		}
	}

	jobCtx, cancel := context.WithCancel(context.Background())
	j := &job{id: newID(), command: c.command, key: c.key, out: out, decode: c.decode,
		started: time.Now(), cancel: cancel}
	m.mu.Lock()
	m.jobs[j.id] = j
	m.mu.Unlock()
	go func() {
		defer cancel()
		code, _ := m.command(jobCtx, j, append([]string{c.command, "--out", out}, args...)...)
		j.mu.Lock()
		j.code, j.done, j.finished = code, true, time.Now()
		j.mu.Unlock()
	}()
	return jsonResult(map[string]any{
		"status": "started", "job_id": j.id, "out": out,
		"next": "сбор идёт в фоне: спрашивай job_status с этим job_id раз в 30–60 секунд",
	}, false)
}

// ---------- tool inputs ----------

type inputFields struct {
	Link   string `json:"link,omitempty" jsonschema:"одна ссылка; или input"`
	Input  string `json:"input,omitempty" jsonschema:"путь к CSV или JSONL со ссылками"`
	Column string `json:"column,omitempty" jsonschema:"колонка со ссылкой; по умолчанию угадывается по названию"`
	Out    string `json:"out" jsonschema:"путь к JSONL-файлу результатов; тот же out при повторе продолжает с места остановки"`
}

type peopleFields struct {
	People       []string `json:"people,omitempty" jsonschema:"ФИО, кого искать; с input добавляются к каждой строке"`
	PeopleColumn string   `json:"people_column,omitempty" jsonschema:"колонка с ФИО; по умолчанию people, names, фио, лпр…"`
}

func (in inputFields) args() ([]string, error) {
	if in.Input == "-" {
		return nil, errors.New("input не может быть stdin: передай путь к файлу")
	}
	if (in.Link == "") == (in.Input == "") {
		return nil, errors.New("передай link или input — что-то одно")
	}
	var args []string
	if in.Input != "" {
		args = append(args, "--input", in.Input)
	}
	if in.Column != "" {
		args = append(args, "--column", in.Column)
	}
	if in.Link != "" {
		args = append(args, in.Link)
	}
	return args, nil
}

func (p peopleFields) args() []string {
	var args []string
	for _, person := range p.People {
		args = append(args, "--person", person)
	}
	if p.PeopleColumn != "" {
		args = append(args, "--people-column", p.PeopleColumn)
	}
	return args
}

func flagIf(on bool, name string) []string {
	if on {
		return []string{name}
	}
	return nil
}

func intFlag(n int, name string) []string {
	if n > 0 {
		return []string{name, strconv.Itoa(n)}
	}
	return nil
}

type tgInput struct {
	inputFields
	Limit   int  `json:"limit,omitempty" jsonschema:"сколько участников максимум на канал; 0 — без ограничения"`
	Deep    bool `json:"deep,omitempty" jsonschema:"перебрать алфавит, чтобы обойти лимит ~200 недавних участников; намного дольше"`
	Bios    bool `json:"bios,omitempty" jsonschema:"дособрать описания профилей; заметно дольше"`
	MaxBios int  `json:"max_bios,omitempty" jsonschema:"сколько описаний максимум на канал; 0 — все"`
}

type igInput struct {
	inputFields
	peopleFields
	SurnameFirst bool `json:"surname_first,omitempty" jsonschema:"ФИО записаны фамилией вперёд, как в реестрах"`
}

type vkInput struct {
	inputFields
	peopleFields
}

type vkSearchInput struct {
	Input         string   `json:"input,omitempty" jsonschema:"путь к CSV или JSONL: строка — ФИО, город, место работы"`
	Column        string   `json:"column,omitempty" jsonschema:"колонка-ключ строки (по умолчанию source, id, inn, инн…)"`
	Out           string   `json:"out" jsonschema:"путь к JSONL-файлу результатов; тот же out при повторе продолжает с места остановки"`
	People        []string `json:"people,omitempty" jsonschema:"ФИО, кого искать; с input добавляются к каждой строке"`
	PeopleColumn  string   `json:"people_column,omitempty" jsonschema:"колонка с ФИО"`
	City          string   `json:"city,omitempty" jsonschema:"город для всех строк"`
	CityColumn    string   `json:"city_column,omitempty" jsonschema:"колонка с городом"`
	Company       string   `json:"company,omitempty" jsonschema:"место работы для всех строк"`
	CompanyColumn string   `json:"company_column,omitempty" jsonschema:"колонка с местом работы"`
	SurnameFirst  bool     `json:"surname_first,omitempty" jsonschema:"ФИО записаны фамилией вперёд"`
	Limit         int      `json:"limit,omitempty" jsonschema:"искать не больше N человек за запуск; 0 — всех"`
	CompanyFilter bool     `json:"company_filter,omitempty" jsonschema:"сначала искать с фильтром VK «Работа»; удваивает поиски, обычно бесполезно"`
}

func (in vkSearchInput) args() ([]string, error) {
	if in.Input == "-" {
		return nil, errors.New("input не может быть stdin: передай путь к файлу")
	}
	var args []string
	for _, kv := range [][2]string{{"--input", in.Input}, {"--column", in.Column}, {"--people-column", in.PeopleColumn},
		{"--city", in.City}, {"--city-column", in.CityColumn}, {"--company", in.Company}, {"--company-column", in.CompanyColumn}} {
		if kv[1] != "" {
			args = append(args, kv[0], kv[1])
		}
	}
	for _, person := range in.People {
		args = append(args, "--person", person)
	}
	args = append(args, flagIf(in.SurnameFirst, "--surname-first")...)
	args = append(args, flagIf(in.CompanyFilter, "--company-filter")...)
	return append(args, intFlag(in.Limit, "--limit")...), nil
}

type jobInput struct {
	JobID string `json:"job_id,omitempty" jsonschema:"id задачи; пусто — все задачи сеанса"`
}

// ---------- the server ----------

const mcpInstructions = `Сбор контактов из Telegram, Instagram и VK на машине пользователя.
Полные правила — в скилле skill://social-contacts/SKILL.md: прочитай его перед первым сбором.

Коротко: сначала status (при необходимости пользователь войдёт или разрешит
подключение к Chrome). Сборы (tg_members, ig_find, vk_find, vk_contacts,
vk_search) пишут JSONL в out и идут в фоне: следи за ними job_status.
Заблокированное (капча, лимит, сеть, закрытое сообщество) — не «никого нет».
Совпадение человека — только фамилия вместе с именем. Найденное — личные
данные: держи их в файлах пользователя и никуда не отправляй.`

func (m *mcpServer) server() *mcp.Server {
	caps := &mcp.ServerCapabilities{}
	caps.AddExtension(skillsExtension, map[string]any{})
	srv := mcp.NewServer(
		&mcp.Implementation{Name: "social-contacts", Title: "Контакты из соцсетей", Version: version},
		&mcp.ServerOptions{Instructions: mcpInstructions, Capabilities: caps},
	)
	srv.AddResource(&mcp.Resource{URI: skillURI, Name: "social-contacts", MIMEType: "text/markdown",
		Title: "Контакты из соцсетей: как собирать"},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
				{URI: skillURI, MIMEType: "text/markdown", Text: mcpSkill},
			}}, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "status", Title: "Можно ли собирать",
		Description: "Проверить, доступен ли Chrome пользователя и выполнен ли вход в Telegram Web, Instagram " +
			"(без network — оба) или VK (vk-web, для vk_search); vk — задан ли токен VK. Если клиент умеет, " +
			"сам попросит пользователя войти или разрешить подключение. status ok — можно собирать.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in statusInput) (*mcp.CallToolResult, any, error) {
		code, report, said := m.check(ctx, req.Session, in.Network)
		return jsonResult(map[string]any{"status": kind(code), "report": report, "messages": orEmpty(said)},
			code != exitOK), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "open_login", Title: "Открыть вкладку входа",
		Description: "Открыть или вывести вперёд вкладку Telegram Web, Instagram или VK в Chrome пользователя, " +
			"чтобы он вошёл. Войти за пользователя нельзя: попроси его сказать, когда готово, и проверь status.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in networkInput) (*mcp.CallToolResult, any, error) {
		var stderr bytes.Buffer
		code, out := m.command(ctx, &stderr, "open", in.Network)
		var opened any
		_ = json.Unmarshal([]byte(out), &opened)
		return jsonResult(map[string]any{"status": kind(code), "tab": opened, "messages": orEmpty(messages(stderr.String()))},
			code != exitOK), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "tg_members", Title: "Участники Telegram",
		Description: "Участники Telegram-каналов и групп: имена, @юзернеймы, телефоны тех, кто их не скрыл. " +
			"Ссылка https://t.me/name или @name; у канала-вещателя берётся его группа обсуждений. Telegram " +
			"ограничивает частоту, поэтому файл каналов может идти часами. Запускает задачу в фоне.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in tgInput) (*mcp.CallToolResult, any, error) {
		args, err := in.inputFields.args()
		if err != nil {
			return failure("bad_arguments", err.Error()), nil, nil
		}
		args = append(args, intFlag(in.Limit, "--limit")...)
		args = append(args, flagIf(in.Deep, "--deep")...)
		args = append(args, flagIf(in.Bios, "--bios")...)
		args = append(args, intFlag(in.MaxBios, "--max-bios")...)
		return m.start(ctx, req.Session, collection{"tg-members", "telegram", "telegram", decodeTelegram},
			in.Out, args), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "ig_find", Title: "Люди среди подписчиков Instagram",
		Description: "Найти названных людей (people или people_column) среди подписчиков Instagram-профилей. " +
			"Запускает задачу в фоне.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in igInput) (*mcp.CallToolResult, any, error) {
		args, err := in.inputFields.args()
		if err != nil {
			return failure("bad_arguments", err.Error()), nil, nil
		}
		args = append(args, in.peopleFields.args()...)
		args = append(args, flagIf(in.SurnameFirst, "--surname-first")...)
		return m.start(ctx, req.Session, collection{"ig-find", "instagram", "instagram", decodeInstagram},
			in.Out, args), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "vk_find", Title: "Люди среди подписчиков VK",
		Description: "Найти названных людей среди подписчиков сообществ VK через API VK (браузер не нужен; " +
			"нужен VK_ACCESS_TOKEN или VK_SERVICE_TOKEN в окружении сервера). Запускает задачу в фоне.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in vkInput) (*mcp.CallToolResult, any, error) {
		args, err := in.inputFields.args()
		if err != nil {
			return failure("bad_arguments", err.Error()), nil, nil
		}
		return m.start(ctx, req.Session, collection{"vk-find", "vk-api", "vk", decodeVK},
			in.Out, append(args, in.peopleFields.args()...)), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "vk_contacts", Title: "Контакты сообществ VK",
		Description: "Публичные контакты сообществ VK (блок «Контакты») через API VK: дешёвый первый шаг " +
			"перед vk_find. people отмечают контакты, которые и есть эти люди. Запускает задачу в фоне.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in vkInput) (*mcp.CallToolResult, any, error) {
		args, err := in.inputFields.args()
		if err != nil {
			return failure("bad_arguments", err.Error()), nil, nil
		}
		return m.start(ctx, req.Session, collection{"vk-contacts", "vk-api", "vk", decodeVKContacts},
			in.Out, append(args, in.peopleFields.args()...)), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "vk_search", Title: "Поиск людей VK",
		Description: "Найти людей в поиске людей VK по ФИО, городу и месту работы (в браузере, нужен вход в VK). " +
			"Ссылок не берёт: строка input — ФИО, город, место работы, ключ (ИНН). Между поисками пауза, " +
			"100 человек — 15–30 минут. Запускает задачу в фоне.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in vkSearchInput) (*mcp.CallToolResult, any, error) {
		args, err := in.args()
		if err != nil {
			return failure("bad_arguments", err.Error()), nil, nil
		}
		return m.start(ctx, req.Session, collection{"vk-search", "vk-web", "vk-web", decodeVKSearch},
			in.Out, args), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "job_status", Title: "Как идёт сбор",
		Description: "Состояние фоновых сборов: state running/finished, status по завершении " +
			"(ok, not_found, partly_blocked, browser_unavailable, not_logged_in…), последние строки прогресса " +
			"и summary — сколько источников в out найдено, не найдено, заблокировано.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in jobInput) (*mcp.CallToolResult, any, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if in.JobID == "" {
			all := []map[string]any{}
			for _, j := range m.jobs {
				all = append(all, j.report())
			}
			return jsonResult(map[string]any{"jobs": all}, false), nil, nil
		}
		j := m.jobs[in.JobID]
		if j == nil {
			return failure("not_found", "нет задачи "+in.JobID), nil, nil
		}
		return jsonResult(j.report(), false), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "job_cancel", Title: "Остановить сбор",
		Description: "Остановить фоновый сбор. Готовое остаётся в out; запуск с тем же out продолжит с места остановки.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in jobInput) (*mcp.CallToolResult, any, error) {
		m.mu.Lock()
		j := m.jobs[in.JobID]
		m.mu.Unlock()
		if j == nil {
			return failure("not_found", "нет задачи "+in.JobID), nil, nil
		}
		j.cancel()
		return jsonResult(map[string]any{"status": "cancelling", "job_id": j.id}, false), nil, nil
	})

	return srv
}

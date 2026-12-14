package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/answer"
	"github.com/fabriziosalmi/fab-cli/internal/ctxprofile"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/version"
	"github.com/fabriziosalmi/fab-cli/internal/workflows"
)

const ProtocolVersion = "2024-11-05"

type ServerOptions struct {
	ConfigDir    string
	BinDir       string
	KnowledgeDir string
	Posture      posture.Mode
	Compact      bool
	CompactBytes int
	Progressive  bool
	Profile      string // full (default), gate, kb, ops
}

type Server struct {
	opts ServerOptions
}

func NewServer(opts ServerOptions) *Server {
	if opts.ConfigDir == "" {
		opts.ConfigDir = registry.DefaultConfigDir()
	}
	if opts.BinDir == "" {
		opts.BinDir = installer.DefaultBinDir()
	}
	if opts.KnowledgeDir == "" {
		opts.KnowledgeDir = knowledge.DefaultDir()
	}
	if opts.Posture == "" {
		opts.Posture = posture.Airgap
	}
	if opts.CompactBytes <= 0 {
		opts.CompactBytes = 4000
	}
	if opts.Profile == "" {
		opts.Profile = "full"
	}
	return &Server{opts: opts}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"` // null when the request could not be read
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func toolDefinitions() []toolDef {
	return []toolDef{
		{
			Name:        "fab_status",
			Description: "Show fab posture (airgap/online), registry status, and tool readiness counts.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "fab_list",
			Description: "List all registered public and private tools with aliases and installation status.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "fab_ask",
			Description: "Search offline verified FabGPT knowledge base (0 bytes network).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query or topic slug"},
					"limit": map[string]any{"type": "integer", "description": "Max matches (default 3)"},
				},
			},
		},
		{
			Name:        "fab_code",
			Description: "Extract deterministic remediation code snippets from offline knowledge base.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query or topic slug"},
					"limit": map[string]any{"type": "integer", "description": "Max matches (default 3)"},
				},
			},
		},
		{
			Name:        "fab_porta",
			Description: "Offline TCP/UDP port reference lookup by port number or service name.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Port number or service name (empty lists all)"},
				},
			},
		},
		{
			Name:        "fab_gate",
			Description: "Run fast deterministic quality and security gate with git-infra repo status check.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"dir"},
				"properties": map[string]any{
					"repo":   map[string]any{"type": "string", "description": "Name in git-infra (default: the name of the repository directory)"},
					"dir":    map[string]any{"type": "string", "description": "Absolute path of the repository"},
					"strict": map[string]any{"type": "boolean", "description": "Fail when optional gate tools are missing"},
				},
			},
		},
		{
			Name:        "fab_ship",
			Description: "Pre-release guardrail via git-infra. Defaults to dry_run=true, which only checks the preflight and never reports ready: pass dry_run=false to run the registered tests and the gate, which leaves a receipt. check=true runs nothing and tells whether that receipt still vouches for the current code: release only when it answers valid.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"dir"},
				"properties": map[string]any{
					"check":   map[string]any{"type": "boolean", "description": "Only judge the receipt of the last run (default false)"},
					"commit":  map[string]any{"type": "string", "description": "With check: judge this commit instead of the work tree"},
					"repo":    map[string]any{"type": "string", "description": "Name in git-infra (default: the name of the repository directory)"},
					"dir":     map[string]any{"type": "string", "description": "Absolute path of the repository"},
					"env":     map[string]any{"type": "string", "description": "Target environment name (not with check)"},
					"dry_run": map[string]any{"type": "boolean", "description": "Preview guardrail without executing test command (default true, not with check)"},
				},
			},
		},
		{
			Name:        "fab_explain",
			Description: "Map SARIF 2.1.0, gitleaks, semgrep or other JSON security findings to offline canonical explanations and fix snippets. A report without findings gives findings_count 0; JSON that it does not know is an error.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"payload"},
				"properties": map[string]any{
					"payload": map[string]any{"type": "string", "description": "SARIF 2.1.0 JSON, findings JSON, or plain text findings"},
					"limit":   map[string]any{"type": "integer", "description": "Max matches per finding (default 2)"},
				},
			},
		},
		{
			Name:        "fab_eu_check",
			Description: "Run EU compliance and edge audit (scanprivacy + agssh + certmate) on a target domain; requires online posture.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"target"},
				"properties": map[string]any{
					"target": map[string]any{"type": "string", "description": "Target domain or URL"},
					"strict": map[string]any{"type": "boolean", "description": "Fail if any check tool is missing"},
				},
			},
		},
		{
			Name:        "fab_ctx",
			Description: "List the shared fab environment profiles, which one is active and the names of their variables (read-only: never the values).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string", "description": "Optional profile name to inspect"},
				},
			},
		},
		{
			Name:        "fab_verify",
			Description: "Offline Ed25519 signature and SHA256 verification of a local artifact.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"file", "sig", "pubkey"},
				"properties": map[string]any{
					"file":   map[string]any{"type": "string", "description": "Path to local artifact file"},
					"sig":    map[string]any{"type": "string", "description": "Signature file path, hex, or base64"},
					"pubkey": map[string]any{"type": "string", "description": "Ed25519 public key file path, hex, or base64"},
				},
			},
		},
		{
			Name:        "fab_repo",
			Description: "Read offline token-budgeted documentation for a public repo (128..8192 tokens) or list all indexed repos.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"repo":   map[string]any{"type": "string", "description": "Repository name (omit or set list=true to list all repos)"},
					"tokens": map[string]any{"type": "integer", "description": "Token budget: 128, 256, 512, 1024 (default), 2048, 4096, 8192"},
					"list":   map[string]any{"type": "boolean", "description": "List all available repos"},
				},
			},
		},
		{
			Name:        "fab_define",
			Description: "Search offline Small Worlds Italian knowledge base (1,380 concepts across 15 domains, <= 255B answers).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":    map[string]any{"type": "string", "description": "Concept, slug, or canonical ID (e.g. AST-001, big-bang)"},
					"category": map[string]any{"type": "string", "description": "Optional 3-letter domain filter (INF, PHY, MAT, ...)"},
					"limit":    map[string]any{"type": "integer", "description": "Max matches (default 3)"},
				},
			},
		},
		{
			Name:        "fab_find",
			Description: "Unified offline search across registry tools, recipes, data packs, repodocs, fabgpt-faq, and small-worlds.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query"},
					"limit": map[string]any{"type": "integer", "description": "Max matches per source (default 3)"},
				},
			},
		},
		{
			Name:        "fab_cmd",
			Description: "Deterministic OS/tool-aware command dictionary and operational graph (read-only: search, render, or graph; never executes).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":         map[string]any{"type": "string", "description": "Exact recipe ID to render or traverse"},
					"query":      map[string]any{"type": "string", "description": "Search query across recipe IDs, titles, and tags"},
					"domain":     map[string]any{"type": "string", "description": "Optional domain filter: net, sys, app, sec, pve"},
					"params":     map[string]any{"type": "object", "description": "Typed parameter bindings (e.g. {\"host\": \"example.com\"})"},
					"graph":      map[string]any{"type": "boolean", "description": "Return cycle-safe operational graph from id"},
					"ready_only": map[string]any{"type": "boolean", "description": "Filter search to locally ready recipes"},
					"limit":      map[string]any{"type": "integer", "description": "Max search matches (default 10)"},
				},
			},
		},
	}
}

// ToolNames returns all registered MCP tool names (used by PARITY_MATRIX tests).
func ToolNames() []string {
	defs := toolDefinitions()
	names := make([]string, 0, len(defs))
	for _, d := range defs {
		names = append(names, d.Name)
	}
	return names
}

// stopGrace is how long Serve waits, once told to stop, for the running calls to
// take down the processes they started.
const stopGrace = 5 * time.Second

// maxRunning is how many calls that start processes run at the same time. The
// others wait, and can be cancelled while they do.
const maxRunning = 4

// session is one client connection. Calls that start processes run beside the
// loop, so that a client can still ping or cancel while the tests run.
type session struct {
	srv *Server

	write sync.Mutex
	enc   *json.Encoder

	running sync.WaitGroup
	slots   chan struct{}
	mu      sync.Mutex
	cancels map[string]context.CancelFunc // by request id
}

func (c *session) send(resp rpcResponse) error {
	c.write.Lock()
	defer c.write.Unlock()
	return c.enc.Encode(resp)
}

// start answers req from a goroutine. A cancelled request gets no answer, as the
// protocol wants.
func (c *session) start(ctx context.Context, req rpcRequest) {
	ctx, cancel := context.WithCancel(ctx)
	id := string(req.ID)
	c.mu.Lock()
	c.cancels[id] = cancel
	c.mu.Unlock()

	c.running.Add(1)
	go func() {
		defer c.running.Done()
		defer cancel()
		var resp rpcResponse
		select {
		case c.slots <- struct{}{}:
			resp = c.srv.handle(ctx, req)
			<-c.slots
		case <-ctx.Done():
		}
		c.mu.Lock()
		delete(c.cancels, id)
		c.mu.Unlock()
		if ctx.Err() == nil {
			_ = c.send(resp) // a broken pipe also ends the loop, through stdin
		}
	}()
}

func (c *session) cancel(params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if stop, ok := c.cancels[string(p.RequestID)]; ok {
		stop()
	}
}

// startsProcesses reports whether req calls a tool that runs other programs, and
// so may take minutes. The others read local files and are answered in order.
func startsProcesses(req rpcRequest) bool {
	if req.Method != "tools/call" {
		return false
	}
	var p struct {
		Name      string `json:"name"`
		Arguments struct {
			Tool string `json:"tool"`
		} `json:"arguments"`
	}
	_ = json.Unmarshal(req.Params, &p) // a malformed call is refused by handle
	name := p.Name
	if name == "fab_call" {
		name = strings.TrimSpace(p.Arguments.Tool)
	}
	return name == "fab_ship" || name == "fab_gate" || name == "fab_eu_check"
}

// maxLine is the longest request that is read.
const maxLine = 8 << 20

// inputLine is one request as it came, or the fact that one was too long.
type inputLine struct {
	text    string
	tooLong bool
}

// readLine reads up to the end of a line without keeping more than limit bytes: a
// request that is too long gets an error, and the ones after it an answer.
func readLine(r *bufio.Reader, limit int) (inputLine, error) {
	var buf []byte
	var line inputLine
	for {
		part, err := r.ReadSlice('\n')
		if !line.tooLong {
			if buf = append(buf, part...); len(buf) > limit {
				buf, line.tooLong = nil, true
			}
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			line.text = strings.TrimSpace(string(buf))
			return line, err
		}
	}
}

// Serve runs the newline-delimited JSON-RPC 2.0 MCP loop until EOF or context
// cancel. At EOF it still answers the calls that are running.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	c := &session{srv: s, enc: json.NewEncoder(w), cancels: map[string]context.CancelFunc{}, slots: make(chan struct{}, maxRunning)}

	// Reading stdin cannot be interrupted, so it happens in its own goroutine:
	// the loop below stays responsive to Ctrl-C and SIGTERM.
	lines := make(chan inputLine)
	readErr := make(chan error, 1)
	go func() {
		defer close(lines)
		in := bufio.NewReaderSize(r, 64*1024)
		for {
			line, err := readLine(in, maxLine)
			if line.text != "" || line.tooLong {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				readErr <- err
				return
			}
		}
	}()

	callCtx, stopCalls := context.WithCancel(ctx)
	defer stopCalls()
	idle := func() <-chan struct{} {
		done := make(chan struct{})
		go func() { c.running.Wait(); close(done) }()
		return done
	}
	stopped := func(err error) error {
		stopCalls()
		select {
		case <-idle():
		case <-time.After(stopGrace):
		}
		return err
	}

	for {
		var in inputLine
		var open bool
		select {
		case <-ctx.Done():
			return stopped(ctx.Err())
		case in, open = <-lines:
		}
		if !open {
			break
		}
		if in.tooLong {
			_ = c.send(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32600, Message: fmt.Sprintf("the request is over %d MiB and was not read", maxLine>>20)},
			})
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal([]byte(in.text), &req); err != nil {
			_ = c.send(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}

		// Notifications (no id) do not receive a response.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			if req.Method == "notifications/cancelled" {
				c.cancel(req.Params)
			}
			continue
		}

		if startsProcesses(req) {
			c.start(callCtx, req)
			continue
		}
		if err := c.send(s.handle(callCtx, req)); err != nil {
			return stopped(err)
		}
	}
	select {
	case <-idle():
	case <-ctx.Done():
		return stopped(ctx.Err())
	}
	select {
	case err := <-readErr:
		return err
	default:
		return ctx.Err()
	}
}

// instructions tell an agent when to call fab: clients show them to the model
// together with the tools.
func (s *Server) instructions() string {
	var out []string
	if s.isToolAllowedInProfile("fab_ship") {
		out = append(out, `Before a release, a tag, a publish or a deploy, call fab_ship with check=true and dir=<absolute path of the repository>. Go on only when state is "valid". Otherwise call fab_ship with dry_run=false, which runs the registered tests and the gate and can take up to 30 minutes, fix what fails, then check again. A dry run, a fab_gate verdict and tests you ran yourself are not a receipt. fab releases nothing: that stays with the user.`)
	}
	if s.isToolAllowedInProfile("fab_find") {
		out = append(out, `For infrastructure and security questions, fab_find searches offline. A result is an answer only when "answered" is true; otherwise it is a list of close topics.`)
	}
	if s.opts.Progressive && len(out) > 0 {
		out = append(out, `Every tool except fab_find goes through fab_call.`)
	}
	return strings.Join(out, "\n")
}

// decodeArgs refuses what it does not understand. A misspelled or mistyped
// argument that is dropped changes the question: {"check":"true"} would become a
// dry run, and its success would read as a valid receipt.
func decodeArgs(raw json.RawMessage, into any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var given map[string]json.RawMessage
	if err := json.Unmarshal(raw, &given); err != nil {
		return errors.New("invalid arguments: an object is expected")
	}
	for name, value := range given {
		var v any
		if err := json.Unmarshal(value, &v); err != nil {
			return errors.New("invalid arguments: " + err.Error())
		}
		if at, found := nullIn(v); found { // Go would read it as the default
			return fmt.Errorf("invalid arguments: %q is null: give it a value or leave it out", name+at)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("invalid arguments: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// nullIn returns where a value has a null, at any depth: ".params.host".
func nullIn(v any) (at string, found bool) {
	switch v := v.(type) {
	case nil:
		return "", true
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if at, found := nullIn(v[key]); found {
				return "." + key + at, true
			}
		}
	case []any:
		for i, item := range v {
			if at, found := nullIn(item); found {
				return fmt.Sprintf("[%d]%s", i, at), true
			}
		}
	}
	return "", false
}

// repoDir checks the directory of a tool that judges a repository. The server
// runs where its client started it, which need not be the repository meant.
func repoDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("dir is required: the absolute path of the repository")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("dir %q is not a directory", dir)
	}
	return nil
}

func (s *Server) handle(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		result := map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "fab",
				"version": version.Version,
			},
		}
		if text := s.instructions(); text != "" {
			result["instructions"] = text
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": s.activeToolDefinitions()},
		}
	case "tools/call":
		return s.handleToolCall(ctx, req)
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method %q not found", req.Method)},
		}
	}
}

func (s *Server) handleToolCall(ctx context.Context, req rpcRequest) rpcResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
		}
	}

	payload, isErr := s.dispatchTool(ctx, params.Name, params.Arguments)
	rawBytes, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		rawBytes = []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
		isErr = true
	}
	text := string(rawBytes)
	if s.opts.Compact && len(text) > s.opts.CompactBytes {
		half := s.opts.CompactBytes / 2
		omitted := len(text) - s.opts.CompactBytes
		text = text[:half] + fmt.Sprintf("\n... [fab mcp --compact omitted %d bytes] ...\n", omitted) + text[len(text)-half:]
	}

	return rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"content": []map[string]string{
				{"type": "text", "text": text},
			},
			"isError": isErr,
		},
	}
}

func (s *Server) dispatchTool(ctx context.Context, name string, rawArgs json.RawMessage) (any, bool) {
	if s.opts.Progressive {
		switch name {
		case "fab_discover":
			return s.toolDiscover(rawArgs)
		case "fab_call":
			return s.toolCallProxy(ctx, rawArgs)
		case "fab_find":
			if s.isToolAllowedInProfile(name) {
				return s.toolFind(rawArgs)
			}
			return map[string]string{"error": fmt.Sprintf("tool %q is not enabled in MCP profile %q", name, s.opts.Profile)}, true
		default:
			return map[string]string{"error": fmt.Sprintf("tool %q must be invoked via fab_call in --progressive mode", name)}, true
		}
	}
	if !s.isToolAllowedInProfile(name) {
		return map[string]string{"error": fmt.Sprintf("tool %q is not enabled in MCP profile %q", name, s.opts.Profile)}, true
	}
	return s.dispatchNativeTool(ctx, name, rawArgs)
}

func (s *Server) dispatchNativeTool(ctx context.Context, name string, rawArgs json.RawMessage) (any, bool) {
	switch name {
	case "fab_status":
		return s.toolStatus()
	case "fab_list":
		return s.toolList()
	case "fab_ask":
		return s.toolKnowledge(rawArgs, false)
	case "fab_code":
		return s.toolKnowledge(rawArgs, true)
	case "fab_porta":
		return s.toolPorta(rawArgs)
	case "fab_gate":
		return s.toolGate(ctx, rawArgs)
	case "fab_ship":
		return s.toolShip(ctx, rawArgs)
	case "fab_explain":
		return s.toolExplain(rawArgs)
	case "fab_eu_check":
		return s.toolEUCheck(ctx, rawArgs)
	case "fab_ctx":
		return s.toolCtx(rawArgs)
	case "fab_verify":
		return s.toolVerify(rawArgs)
	case "fab_repo":
		return s.toolRepo(rawArgs)
	case "fab_define":
		return s.toolDefine(rawArgs)
	case "fab_find":
		return s.toolFind(rawArgs)
	case "fab_cmd":
		return s.toolCmd(rawArgs)
	default:
		return map[string]string{"error": fmt.Sprintf("unknown tool %q", name)}, true
	}
}

func (s *Server) toolStatus() (any, bool) {
	reg, err := registry.Load(s.opts.ConfigDir)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	ready, missing := 0, 0
	for _, t := range reg.Tools {
		if _, err := installer.LookBinary(s.opts.BinDir, t.Binary); err == nil {
			ready++
		} else {
			missing++
		}
	}
	return map[string]any{
		"version":               version.Version,
		"posture":               s.opts.Posture,
		"enforcement":           netguard.Status(),
		"tools_total":           len(reg.Tools),
		"tools_ready":           ready,
		"tools_missing":         missing,
		"local_registry_loaded": reg.LocalLoaded,
	}, false
}

func (s *Server) toolList() (any, bool) {
	reg, err := registry.Load(s.opts.ConfigDir)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	type item struct {
		Name      string   `json:"name"`
		Aliases   []string `json:"aliases,omitempty"`
		Layer     string   `json:"layer"`
		Network   string   `json:"network"`
		Installed bool     `json:"installed"`
	}
	out := make([]item, 0, len(reg.Tools))
	for _, t := range reg.Tools {
		_, err := installer.LookBinary(s.opts.BinDir, t.Binary)
		out = append(out, item{
			Name:      t.Name,
			Aliases:   t.Aliases,
			Layer:     t.Layer,
			Network:   t.Network,
			Installed: err == nil,
		})
	}
	return map[string]any{"tools": out}, false
}

func (s *Server) toolKnowledge(rawArgs json.RawMessage, codeOnly bool) (any, bool) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if strings.TrimSpace(a.Query) == "" {
		return map[string]string{"error": "query is required"}, true
	}
	store, err := knowledge.LoadStore(s.opts.KnowledgeDir)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if a.Limit <= 0 {
		a.Limit = 3
	}
	matches := store.Search(a.Query, codeOnly, a.Limit)
	answered := len(matches) > 0 && matches[0].Confident
	return map[string]any{"query": a.Query, "answered": answered, "matches": matches}, false
}

func (s *Server) toolPorta(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Query string `json:"query"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	ports := knowledge.LookupPort(a.Query)
	return map[string]any{"query": a.Query, "ports": ports}, len(ports) == 0
}

func (s *Server) toolGate(ctx context.Context, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Repo   string `json:"repo"`
		Dir    string `json:"dir"`
		Strict bool   `json:"strict"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if err := repoDir(a.Dir); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rep, err := workflows.RunGate(cctx, workflows.GateOptions{
		Repo:      a.Repo,
		Dir:       a.Dir,
		Strict:    a.Strict,
		BinDir:    s.opts.BinDir,
		ConfigDir: s.opts.ConfigDir,
		Online:    s.opts.Posture == posture.Online,
	})
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	return rep, !rep.Passed
}

func (s *Server) toolShip(ctx context.Context, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Repo   string `json:"repo"`
		Dir    string `json:"dir"`
		Env    string `json:"env"`
		DryRun *bool  `json:"dry_run"`
		Check  bool   `json:"check"`
		Commit string `json:"commit"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if err := repoDir(a.Dir); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	switch {
	case a.Commit != "" && !a.Check:
		return map[string]string{"error": "commit only goes with check=true: the tests run on the work tree"}, true
	case a.Check && (a.DryRun != nil || a.Env != ""):
		return map[string]string{"error": "check=true runs nothing: it takes no dry_run and no env"}, true
	}
	dryRun := true
	if a.DryRun != nil {
		dryRun = *a.DryRun
	}
	cctx, cancel := context.WithTimeout(ctx, workflows.ShipTimeout)
	defer cancel()
	if a.Check {
		rep, err := workflows.CheckReceipt(cctx, workflows.CheckOptions{
			Repo: a.Repo, Dir: a.Dir, Commit: a.Commit, BinDir: s.opts.BinDir, Online: s.opts.Posture == posture.Online,
		})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return rep, !rep.Valid
	}
	rep, err := workflows.RunShip(cctx, workflows.ShipOptions{
		Repo:      a.Repo,
		Dir:       a.Dir,
		Env:       a.Env,
		DryRun:    dryRun,
		Detached:  true,
		BinDir:    s.opts.BinDir,
		ConfigDir: s.opts.ConfigDir,
		Online:    s.opts.Posture == posture.Online,
	})
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	return rep, !rep.Ready && !(rep.DryRun && rep.PreflightOK)
}

func (s *Server) toolExplain(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Payload string `json:"payload"`
		Limit   int    `json:"limit"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if strings.TrimSpace(a.Payload) == "" {
		return map[string]string{"error": "payload is required"}, true
	}
	findings, err := knowledge.ParseFindings([]byte(a.Payload))
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if len(findings) == 0 {
		return map[string]any{"findings_count": 0, "explanations": []knowledge.Explanation{}}, false
	}
	store, err := knowledge.LoadStore(s.opts.KnowledgeDir)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if a.Limit <= 0 {
		a.Limit = 2
	}
	return map[string]any{
		"findings_count": len(findings),
		"explanations":   store.ExplainFindings(findings, a.Limit),
	}, false
}

func (s *Server) toolEUCheck(ctx context.Context, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Target string `json:"target"`
		Strict bool   `json:"strict"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if strings.TrimSpace(a.Target) == "" {
		return map[string]string{"error": "target is required"}, true
	}
	if err := posture.CheckNetwork(s.opts.Posture, "required"); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	ectx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	rep, err := workflows.RunEUCheck(ectx, workflows.EUCheckOptions{
		Target: a.Target,
		Strict: a.Strict,
		BinDir: s.opts.BinDir,
	})
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	return rep, !rep.Passed
}

func (s *Server) toolCtx(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Name string `json:"name"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	st, err := ctxprofile.Load(s.opts.ConfigDir)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if a.Name != "" {
		p, ok := st.Outline(a.Name)
		if !ok {
			return map[string]string{"error": fmt.Sprintf("profile %q not found", a.Name)}, true
		}
		return p, false
	}
	profiles := make([]ctxprofile.Outline, 0, len(st.Profiles))
	for _, name := range st.SortedNames() {
		p, _ := st.Outline(name)
		profiles = append(profiles, p)
	}
	return map[string]any{"active": st.Active, "profiles": profiles}, false
}

func (s *Server) toolVerify(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		File   string `json:"file"`
		Sig    string `json:"sig"`
		PubKey string `json:"pubkey"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if a.File == "" || a.Sig == "" || a.PubKey == "" {
		return map[string]string{"error": "file, sig, and pubkey are required"}, true
	}
	res, err := installer.VerifyFileEd25519(a.File, a.Sig, a.PubKey)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	return res, !res.Valid
}

func (s *Server) toolRepo(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Repo   string `json:"repo"`
		Tokens int    `json:"tokens"`
		List   bool   `json:"list"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	dir := filepath.Join(s.opts.KnowledgeDir, "repodocs")
	if a.List || strings.TrimSpace(a.Repo) == "" {
		repos, err := knowledge.ListRepoDocs(dir)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]any{"count": len(repos), "repos": repos}, false
	}
	doc, err := knowledge.LoadRepoDoc(dir, a.Repo, a.Tokens)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	return doc, false
}

func (s *Server) toolDefine(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Query    string `json:"query"`
		Category string `json:"category"`
		Limit    int    `json:"limit"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if strings.TrimSpace(a.Query) == "" {
		return map[string]string{"error": "query is required"}, true
	}
	store, err := knowledge.LoadSmallWorlds(filepath.Join(s.opts.KnowledgeDir, "small-worlds"))
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if a.Limit <= 0 {
		a.Limit = 3
	}
	return map[string]any{
		"query":    a.Query,
		"category": a.Category,
		"matches":  store.Search(a.Query, a.Category, a.Limit),
	}, false
}

func (s *Server) toolFind(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if strings.TrimSpace(a.Query) == "" {
		return map[string]string{"error": "query is required"}, true
	}
	if a.Limit <= 0 {
		a.Limit = 3
	}
	reg, err := registry.Load(s.opts.ConfigDir)
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	return answer.FindAll(answer.Sources{
		Registry:     reg,
		ConfigDir:    s.opts.ConfigDir,
		KnowledgeDir: s.opts.KnowledgeDir,
		BinDir:       s.opts.BinDir,
	}, a.Query, a.Limit), false
}

// scalar is a recipe parameter: agents write a port as 443 or as "443".
type scalar string

func (v *scalar) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		*v = scalar(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return fmt.Errorf("params take text or numbers, not %s", raw)
	}
	*v = scalar(number)
	return nil
}

func (s *Server) toolCmd(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		ID        string            `json:"id"`
		Query     string            `json:"query"`
		Domain    string            `json:"domain"`
		Params    map[string]scalar `json:"params"`
		Graph     bool              `json:"graph"`
		ReadyOnly bool              `json:"ready_only"`
		Limit     int               `json:"limit"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}

	params := make(map[string]string, len(a.Params))
	for k, v := range a.Params {
		params[k] = string(v)
	}

	store, err := recipes.Load(s.opts.ConfigDir, filepath.Join(s.opts.KnowledgeDir, "recipes"))
	if err != nil {
		return map[string]string{"error": err.Error()}, true
	}

	if a.ID != "" {
		if a.Graph {
			g, err := store.BuildGraph(a.ID, params, 3)
			if err != nil {
				return map[string]string{"error": err.Error()}, true
			}
			return map[string]any{"mode": "graph", "graph": g}, false
		}
		res, err := store.Resolve(a.ID, params, runtime.GOOS, s.opts.BinDir)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]any{"mode": "render", "resolved": res}, false
	}

	if a.Limit <= 0 {
		a.Limit = 10
	}
	matches := store.Search(a.Query, a.Domain, a.ReadyOnly, runtime.GOOS, s.opts.BinDir, a.Limit)
	return map[string]any{"mode": "search", "query": a.Query, "domain": a.Domain, "matches": matches}, len(matches) == 0
}

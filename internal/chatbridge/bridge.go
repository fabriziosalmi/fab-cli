package chatbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/dispatch"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/proc"
)

// Result is the structured response returned by the fabgpt-faq tools.js bridge.
type Result struct {
	Matched  bool           `json:"matched"`
	Kind     string         `json:"kind,omitempty"` // offline_tool, connector_blocked, connector_live
	ID       string         `json:"id,omitempty"`
	Label    string         `json:"label,omitempty"`
	Answer   string         `json:"answer,omitempty"`
	Origins  []string       `json:"origins,omitempty"`
	DataSent string         `json:"data_sent,omitempty"`
	Suggest  []string       `json:"suggest,omitempty"`
	Meta     map[string]any `json:"meta,omitempty"`
}

const bridgeScript = `
'use strict';
const path = require('path');
const toolsPath = process.argv[1];
const mode = process.argv[2];
const query = process.argv[3] || '';

if (mode !== 'online') {
  try { delete globalThis.fetch; } catch (_) {}
  globalThis.fetch = function () {
    return Promise.reject(Object.assign(new Error('AIRGAP_BLOCKED'), { code: 'airgap' }));
  };
}

const T = require(path.resolve(toolsPath));

(async () => {
  // 1. Offline deterministic micro-tools (27+ tools: chmod, jwt, epoch, vram, zfs, http, spf, dmarc, eol, it_calendar...)
  if (typeof T.detect === 'function') {
    const det = T.detect(query);
    if (det && det.answer) {
      process.stdout.write(JSON.stringify({
        matched: true,
        kind: 'offline_tool',
        id: String(det.kind || 'tool'),
        label: String(det.label || det.kind || ''),
        answer: String(det.answer),
        suggest: Array.isArray(det.suggest) ? det.suggest : [],
      }));
      return;
    }
  }

  // 2. Live connectors (34+ zero-key connectors: weather/meteo, rdap, bgp, kev, shodan, osv, epss, crt, fx, ecb, ingv, wiki...)
  if (T.connectors && typeof T.connectors.match === 'function') {
    const hit = T.connectors.match(query);
    if (hit) {
      if (mode !== 'online') {
        process.stdout.write(JSON.stringify({
          matched: true,
          kind: 'connector_blocked',
          id: String(hit.id || ''),
          label: String(hit.label || hit.id || ''),
          origins: Array.isArray(hit.origins) ? hit.origins : [],
          data_sent: String(hit.dataSent || 'query'),
        }));
        return;
      }
      const out = await T.connectors.execute(hit, { oneShot: true });
      process.stdout.write(JSON.stringify({
        matched: true,
        kind: 'connector_live',
        id: String(hit.id || ''),
        label: String((out && out.label) || hit.label || hit.id || ''),
        answer: String((out && out.answer) || ''),
        origins: Array.isArray(hit.origins) ? hit.origins : [],
        meta: (out && out.meta) || {},
      }));
      return;
    }
  }

  process.stdout.write(JSON.stringify({ matched: false }));
})().catch((err) => {
  process.stderr.write(String((err && err.message) || err) + '\n');
  process.exit(1);
});
`

// ResolveToolsBundle locates the Airlock-synced tools.js bundle (or FAB_CHAT_TOOLS_JS override)
// and verifies its SHA256 digest fail-closed against knowledge/manifest.json.
func ResolveToolsBundle(knowledgeDir string) (string, error) {
	if override := strings.TrimSpace(os.Getenv("FAB_CHAT_TOOLS_JS")); override != "" {
		if _, err := os.Stat(override); err != nil {
			return "", fmt.Errorf("FAB_CHAT_TOOLS_JS: %w", err)
		}
		return override, nil
	}
	if knowledgeDir == "" {
		knowledgeDir = knowledge.DefaultDir()
	}
	bundlePath := filepath.Join(knowledgeDir, "tools.js")
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		return "", err
	}
	manifest, err := knowledge.LoadManifest(knowledgeDir)
	if err != nil {
		return "", fmt.Errorf("load knowledge manifest: %w", err)
	}
	// tools.js is code that fab runs: without a recorded digest it does not run.
	if err := knowledge.CheckDigest(manifest.Files, "tools.js", data); err != nil {
		return "", fmt.Errorf("refusing to run the chat tools: %w", err)
	}
	return bundlePath, nil
}

// nodeCommand runs the synced bundle with a credential-free environment and,
// unless the posture is online, without outbound network. limits adds what the
// user asked for. close removes what the limits needed, after the run.
func nodeCommand(ctx context.Context, nodeBin string, mode posture.Mode, limits dispatch.ExecOptions, args ...string) (cmd *exec.Cmd, close func(), err error) {
	limits.ScrubEnv = true
	limits.DenyNetwork = mode != posture.Online
	iso, err := dispatch.Prepare(limits)
	if err != nil {
		return nil, nil, err
	}
	bin, args, env := iso.Command(nodeBin, args)
	cmd = proc.OwnGroup(exec.CommandContext(ctx, bin, args...))
	cmd.Env = env
	return cmd, iso.Close, nil
}

// Query invokes the synced fabgpt-faq tools.js bundle for a free-form query.
// Returns (nil, false, nil) when tools.js or node is unavailable or the query does not match.
func Query(ctx context.Context, knowledgeDir string, mode posture.Mode, limits dispatch.ExecOptions, query string) (*Result, bool, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, false, nil
	}
	toolsPath, err := ResolveToolsBundle(knowledgeDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		return nil, false, nil
	}

	// The blackhole proxies of --airgap-strict stop nothing here: node's fetch does not read them.
	if limits.AirgapStrict {
		mode = posture.Airgap
	}
	timeout := 4 * time.Second
	modeStr := "airgap"
	if mode == posture.Online {
		timeout = 12 * time.Second
		modeStr = "online"
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, done, err := nodeCommand(runCtx, nodeBin, mode, limits, "--no-warnings", "-e", bridgeScript, "--", toolsPath, modeStr, q)
	if err != nil {
		return nil, false, err
	}
	defer done()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, false, fmt.Errorf("chat bridge failed: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}

	var res Result
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return nil, false, fmt.Errorf("parse chat bridge output: %w", err)
	}
	output.CleanAll(&res)
	if !res.Matched {
		return nil, false, nil
	}
	return &res, true, nil
}

// ConnectorInfo describes a live zero-key connector exposed by the synced fabgpt-faq tools.js bundle.
type ConnectorInfo struct {
	ID       string   `json:"id"`
	Group    string   `json:"group,omitempty"`
	Title    string   `json:"title,omitempty"`
	Example  string   `json:"example,omitempty"`
	Origins  []string `json:"origins,omitempty"`
	DataSent string   `json:"data_sent,omitempty"`
}

const catalogScript = `
'use strict';
const path = require('path');
try { delete globalThis.fetch; } catch (_) {}
const T = require(path.resolve(process.argv[1]));
const metaById = Object.create(null);
if (T.connectors && typeof T.connectors.list === 'function') {
  for (const c of T.connectors.list()) {
    metaById[c.id] = c;
  }
}
const out = [];
const seen = Object.create(null);
const cat = (T.connectors && typeof T.connectors.catalog === 'function') ? T.connectors.catalog() : [];
for (const item of cat) {
  const m = metaById[item.id] || {};
  seen[item.id] = true;
  out.push({
    id: String(item.id || ''),
    group: String(item.group || ''),
    title: String(item.title || ''),
    example: String(item.example || ''),
    origins: Array.isArray(m.origins) ? m.origins : [],
    data_sent: String(m.dataSent || '')
  });
}
for (const id of Object.keys(metaById)) {
  if (seen[id]) continue;
  const m = metaById[id];
  out.push({
    id: String(m.id || id),
    group: String(m.category || ''),
    title: '',
    example: '',
    origins: Array.isArray(m.origins) ? m.origins : [],
    data_sent: String(m.dataSent || '')
  });
}
process.stdout.write(JSON.stringify(out));
`

// Catalog returns all live connectors declared by the Airlock-synced tools.js bundle (100% offline).
func Catalog(ctx context.Context, knowledgeDir string) ([]ConnectorInfo, error) {
	toolsPath, err := ResolveToolsBundle(knowledgeDir)
	if err != nil {
		return nil, err
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		return nil, fmt.Errorf("node not found on PATH: %w", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	// Reading the catalog never needs the network, whatever the posture is.
	cmd, done, err := nodeCommand(runCtx, nodeBin, posture.Airgap, dispatch.ExecOptions{}, "--no-warnings", "-e", catalogScript, "--", toolsPath)
	if err != nil {
		return nil, err
	}
	defer done()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("read chat connectors catalog: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	var items []ConnectorInfo
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		return nil, fmt.Errorf("parse chat connectors catalog: %w", err)
	}
	output.CleanAll(&items)
	return items, nil
}

package integration_test

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/query"
)

const (
	extOmpPath      = ".omp/agent/extensions/lamel.ts"
	extPiPath       = ".pi/agent/extensions/lamel.ts"
	extOpenCodePath = ".config/opencode/plugins/lamel.js"
)

func TestE2EOmpPiOpenCodeRecordAndBlame(t *testing.T) {
	r := chaNew(t)
	r.cli("init")
	r.write("pi.txt", "baseline human\nbaseline pi\n")
	baseline := r.commit("Baseline before Pi edit")
	chaWrite(t, filepath.Join(r.home, ".omp/agent/config.yml"), "modelRoles:\n  default: local/omp-model\n", 0600)
	chaWrite(t, filepath.Join(r.home, ".pi/agent/settings.json"), `{"defaultProvider":"local","defaultModel":"pi-model"}`, 0600)
	chaWrite(t, filepath.Join(r.home, ".config/opencode/opencode.json"), `{"model":"local/oc-model"}`, 0600)

	record := func(agent string, event map[string]any) {
		t.Helper()
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		r.record(agent, string(payload))
	}
	for _, tc := range []struct {
		path, tool     string
		direct, failed bool
	}{
		{"omp-direct.txt", "ast_edit", true, false},
		{"omp-config.txt", "edit", false, false},
		{"omp-error.txt", "edit", false, true},
	} {
		event := map[string]any{"event": "tool_call", "toolName": tc.tool, "input": map[string]string{"path": tc.path}}
		if tc.direct {
			event["model"] = map[string]string{"provider": "openai", "id": "direct"}
		}
		record("omp", event)
		r.write(tc.path, "changed\n")
		event["event"], event["isError"] = "tool_result", tc.failed
		record("omp", event)
	}

	r.write("pi.txt", "human change\nbaseline pi\n")
	r.write("pi.txt", "human change\npi change\n")
	r.record("pi", `{"event":"tool_result","toolName":"edit","input":{"path":"pi.txt","oldText":"baseline pi","newText":"pi change"}}`)

	openCode := func(tool string, args map[string]string, edit func()) {
		t.Helper()
		event := map[string]any{"event": "tool.execute.before", "tool": tool, "args": args}
		record("opencode", event)
		edit()
		event["event"] = "tool.execute.after"
		record("opencode", event)
	}
	openCode("write", map[string]string{"filePath": "oc.txt"}, func() { r.write("oc.txt", "oc change\n") })
	openCode("apply_patch", map[string]string{"patchText": "*** Begin Patch\n*** Add File: patch-a.txt\n+first\n*** Add File: patch-b.txt\n+second\n*** End Patch"}, func() {
		r.write("patch-a.txt", "first\n")
		r.write("patch-b.txt", "second\n")
	})

	head := r.commit("Attribute extension edits")
	unknown := chaOwner{kind: "unknown"}
	r.blame("omp-error.txt", unknown)
	for _, tc := range []struct {
		path, agent, model string
		line               int
	}{
		{"omp-direct.txt", "omp", "openai/direct", 1},
		{"omp-config.txt", "omp", "local/omp-model", 1},
		{"pi.txt", "pi", "local/pi-model", 2},
		{"oc.txt", "opencode", "local/oc-model", 1},
		{"patch-a.txt", "opencode", "local/oc-model", 1},
		{"patch-b.txt", "opencode", "local/oc-model", 1},
	} {
		owner := chaOwner{"ai", tc.agent, tc.model}
		if tc.line == 2 {
			r.blame(tc.path, unknown, owner)
		} else {
			r.blame(tc.path, owner)
		}
		var history query.HistoryResult
		if err := json.Unmarshal([]byte(r.cli("history", tc.path, strconv.Itoa(tc.line), "--json")), &history); err != nil {
			t.Fatal(err)
		}
		wantLayers := 1
		if tc.path == "pi.txt" {
			wantLayers++
		}
		if len(history.Layers) != wantLayers {
			t.Fatalf("%s unexpected history: %+v", tc.path, history.Layers)
		}
		if tc.path == "pi.txt" {
			first := history.Layers[0]
			if first.Commit != baseline || first.Actor.Kind != "unknown" {
				t.Errorf("unexpected Pi baseline: %+v", first)
			}
		}
		layer := history.Layers[len(history.Layers)-1]
		if layer.Commit != head || layer.Path != tc.path || layer.StartLine != tc.line || layer.EndLine != tc.line || layer.Actor.Kind != "ai" || layer.Actor.Agent != tc.agent || layer.Actor.Model != tc.model {
			t.Errorf("%s unexpected history layer %+v", tc.path, layer)
		}
	}
}

func TestE2EUnmanagedExtensionProtection(t *testing.T) {
	r := chaNew(t)
	path := filepath.Join(r.home, extOmpPath)
	const original = "export default function custom() {}\n"
	chaWrite(t, path, original, 0600)
	got := r.run("", r.bin, "setup", "--agent", "omp")
	if got.code == 0 || !strings.Contains(got.stderr, "unmanaged") || chaRead(t, path) != original {
		t.Fatalf("unmanaged extension protection failed: exit %d, stderr %q, content %q", got.code, got.stderr, chaRead(t, path))
	}
}

func TestE2EGeneratedExtensionsExecuteInJSRuntime(t *testing.T) {
	runtime, err := exec.LookPath("node")
	if err != nil {
		runtime, err = exec.LookPath("bun")
		if err != nil {
			t.Skip("requires Node or Bun")
		}
	}
	r := chaNew(t)
	r.cli("init")
	r.cli("setup", "--agent", "omp,pi,opencode", "--bin", r.bin, "--json")
	r.write("omp_live.go", "package old\n")
	r.write("omp_err.go", "package old\n")
	r.write("oc_v1.go", "package old\n")
	r.commit("Baseline for live edits")
	tmp := t.TempDir()
	driver := filepath.Join(tmp, "driver.mjs")
	chaWrite(t, driver, extDriver, 0600)
	stageModule := func(src, name string) string {
		dst := filepath.Join(tmp, name)
		chaWrite(t, dst, chaRead(t, src), 0600)
		return dst
	}
	ompMod := stageModule(filepath.Join(r.home, extOmpPath), "omp.mjs")
	piMod := stageModule(filepath.Join(r.home, extPiPath), "pi.mjs")
	ocMod := stageModule(filepath.Join(r.home, extOpenCodePath), "opencode.mjs")
	t.Logf("using %s %s", filepath.Base(runtime), strings.TrimSpace(r.ok("", runtime, "--version").stdout))
	r.ok("", runtime, driver, ompMod, piMod, ocMod)
	r.git("add", ".")
	r.git("commit", "-m", "live extension e2e")
	r.blame("omp_err.go", chaOwner{kind: "unknown"})
	r.blame("oc_failed.go", chaOwner{kind: "unknown"})
	r.blame("oc_read.go", chaOwner{kind: "unknown"})
	for _, tc := range []struct{ path, agent, model, session string }{
		{"omp_live.go", "omp", "openai/gpt-6.2-astra", "omp-live-1"},
		{"pi_live.go", "pi", "anthropic/claude-opus-4-6", "pi-live-1"},
		{"oc_v2.go", "opencode", "openai/gpt-6.2-astra", "oc-v2"},
		{"oc_v1.go", "opencode", "anthropic/claude-sonnet-4-6", "oc-v1"},
	} {
		var result query.BlameResult
		if err := json.Unmarshal([]byte(r.cli("blame", tc.path, "--json")), &result); err != nil {
			t.Fatal(err)
		}
		if result.File != tc.path || len(result.Lines) != 1 {
			t.Fatalf("unexpected blame: %+v", result)
		}
		line := result.Lines[0]
		if line.Kind != "ai" || line.Actor == nil || line.Actor.Agent != tc.agent || line.Actor.Model != tc.model || line.Actor.SessionID != tc.session {
			t.Errorf("%s kind %s actor %+v", tc.path, line.Kind, line.Actor)
		}
	}
}

const extDriver = `import { writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const [omp, pi, opencode] = await Promise.all(
  process.argv.slice(2).map(path => import(pathToFileURL(path).href))
);
delete process.env.LAMEL_BIN;
const repoDir = process.cwd();
function handlers(extension) {
  const handlers = new Map();
  extension.default({ on: (name, fn) => handlers.set(name, fn) });
  return handlers;
}

async function piCall(callbacks, ctx, toolName, input, isError) {
  const toolCallId = input.path;
  await callbacks.get("tool_call")({ toolCallId, toolName, input }, ctx);
  writeFileSync(input.path, "package updated\n");
  await callbacks.get("tool_result")({ toolCallId, isError }, ctx);
}

const ompHooks = handlers(omp);
const ompCtx = {
  cwd: repoDir, model: { provider: "openai", id: "gpt-6.2-astra" },
  sessionManager: { getSessionId: () => "omp-live-1" }
};
for (const [path, failed] of [["omp_live.go", false], ["omp_err.go", true]]) {
  await piCall(ompHooks, ompCtx, "edit", { path, oldText: "package old", newText: "package updated" }, failed);
}
await piCall(handlers(pi), {
  cwd: repoDir, model: { provider: "anthropic", id: "claude-opus-4-6" },
  sessionManager: { getSessionId: () => "pi-live-1" }
}, "write", { path: "pi_live.go" }, false);

const ctx = { directory: repoDir, worktree: repoDir };
async function openCodeCall(plugin, sessionID, tool, filePath) {
  const input = { sessionID, tool, callID: filePath };
  await plugin["tool.execute.before"](input, { args: { filePath } });
  writeFileSync(filePath, "package updated\n");
  await plugin["tool.execute.after"](input, {});
}
const callbacks = new Map();
let signal;
const dispose = await opencode.default.setup({
  location: { directory: repoDir },
  event: { async *subscribe(options) {
    signal = options.signal;
    yield { type: "session.step.started", data: {
      sessionID: "oc-v2", model: { id: "gpt-6.2-astra", providerID: "openai" }
    } };
  } },
  tool: { hook(name, fn) {
    callbacks.set(name, fn);
    return { dispose: () => callbacks.delete(name) };
  } }
});
await new Promise(resolve => setImmediate(resolve));
for (const [file, tool, status] of [
  ["oc_v2.go", "write", "completed"],
  ["oc_failed.go", "write", "error"],
  ["oc_read.go", "read", "completed"]
]) {
  const event = { tool, sessionID: "oc-v2", id: file, input: {} };
  await callbacks.get("execute.before")(event);
  writeFileSync(file, "package updated\n");
  await callbacks.get("execute.after")({ ...event, status, result: { output: "", metadata: { files: [{ file }] } } });
}
await dispose();
if (!signal.aborted || callbacks.size) throw Error("OpenCode subscriptions still active");
const v1 = await opencode.LamelOpenCodePlugin(ctx);
await v1["chat.params"]({ sessionID: "oc-v1", provider: "anthropic", model: "claude-sonnet-4-6" });
await openCodeCall(v1, "oc-v1", "edit", "oc_v1.go");
`

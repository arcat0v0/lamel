package adapter

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestInstallHooks(t *testing.T) {
	agents := []string{"claude-code", "codex-cli", "cursor", "gemini-cli", "antigravity", "omp", "pi", "opencode"}
	if !slices.Equal(HookableAgents(), agents) {
		t.Fatal(HookableAgents())
	}
	for _, c := range []struct {
		name, path, key, matcher string
		events                   []string
	}{
		{"claude-code", ".claude/settings.json", "hooks", "", []string{"PreToolUse", "PostToolUse"}},
		{"codex-cli", ".codex/hooks.json", "hooks", "", []string{"PreToolUse", "PostToolUse", "Stop"}},
		{"cursor", ".cursor/hooks.json", "hooks", "", []string{"afterFileEdit"}},
		{"gemini-cli", ".gemini/settings.json", "hooks", "", []string{"BeforeTool", "AfterTool"}},
		{"antigravity", ".gemini/config/hooks.json", "lamel", "*", []string{"PreToolUse", "PostToolUse"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			opts := SetupOptions{HomeDir: home, Agents: []string{c.name, c.name}, LamelBin: "custom", DryRun: true}
			path := filepath.Join(home, filepath.FromSlash(c.path))
			check := func(action string) SetupChange {
				t.Helper()
				changes, err := InstallHooks(opts)
				if err != nil || len(changes) != 1 || changes[0].Action != action || changes[0].ConfigPath != path || changes[0].Agent != c.name {
					t.Fatalf("%+v %v", changes, err)
				}
				return changes[0]
			}
			change := check("create")
			if !json.Valid([]byte(change.Preview)) || !strings.Contains(change.Preview, "\n") {
				t.Fatal(change)
			}
			entries, err := os.ReadDir(home)
			if err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
			original := `{"counter":9007199254740993,"` + c.key + `":{"custom":[{}],"` + c.events[0] + `":[{"command":"user"}]}}`
			fixture(t, path, original)
			check("update")
			data, err := os.ReadFile(path)
			if err != nil || string(data) != original {
				t.Fatal(string(data), err)
			}
			opts.DryRun = false
			check("update")
			data, err = os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "9007199254740993") {
				t.Fatal(string(data), err)
			}
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			hooks := doc[c.key].(map[string]any)
			if hooks["custom"] == nil || c.name == "cursor" && doc["version"] != float64(1) {
				t.Fatal(doc)
			}
			for i, event := range c.events {
				list := hooks[event].([]any)
				index := 0
				if i == 0 {
					index++
					if list[0].(map[string]any)["command"] != "user" {
						t.Fatal(list)
					}
				}
				if len(list) != index+1 {
					t.Fatal(list)
				}
				hook := list[index].(map[string]any)
				if c.matcher != "" && hook["matcher"] != c.matcher {
					t.Fatal(hook)
				}
				if c.name != "cursor" {
					hook = hook["hooks"].([]any)[0].(map[string]any)
					if hook["type"] != "command" {
						t.Fatal(hook)
					}
				}
				phase := "post"
				if event == "PreToolUse" || event == "BeforeTool" {
					phase = "pre"
				}
				if hook["command"] != "custom record --adapter "+c.name+" --phase "+phase {
					t.Fatal(hook)
				}
			}
			check("unchanged")
			again, err := os.ReadFile(path)
			if err != nil || string(again) != string(data) {
				t.Fatal(string(again), err)
			}
			opts.DryRun = true
			if !json.Valid([]byte(check("unchanged").Preview)) {
				t.Fatal("invalid preview")
			}
		})
	}
	home := t.TempDir()
	changes, err := InstallHooks(SetupOptions{HomeDir: home})
	if err != nil || len(changes) != 8 {
		t.Fatal(changes, err)
	}
	for _, c := range changes {
		data, err := os.ReadFile(c.ConfigPath)
		needle := "lamel record --adapter " + c.Agent
		if filepath.Ext(c.ConfigPath) != ".json" {
			needle = "const adapter = " + strconv.Quote(c.Agent)
		}
		if err != nil || c.Action != "create" || !strings.Contains(string(data), needle) {
			t.Fatal(c, err)
		}
	}
	upgradeHome := t.TempDir()
	agPath := filepath.Join(upgradeHome, ".gemini", "config", "hooks.json")
	fixture(t, agPath, `{"lamel":{"PreToolUse":[{"matcher":"write_file|edit_file","hooks":[{"type":"command","command":"lamel record --adapter antigravity --phase pre"}]}],"PostToolUse":[{"matcher":"write_file|edit_file","hooks":[{"type":"command","command":"lamel record --adapter antigravity --phase post"}]}]}}`)
	upChanges, err := InstallHooks(SetupOptions{HomeDir: upgradeHome, Agents: []string{"antigravity"}})
	if err != nil || len(upChanges) != 1 || upChanges[0].Action != "update" {
		t.Fatalf("upgrade failed: %+v %v", upChanges, err)
	}
	raw, err := os.ReadFile(agPath)
	if err != nil || strings.Contains(string(raw), "write_file|edit_file") || !strings.Contains(string(raw), `"matcher": "*"`) {
		t.Fatalf("expected matcher upgrade in-place, got: %s %v", string(raw), err)
	}
}

func TestInstallFailuresPreserveConfiguration(t *testing.T) {
	for _, original := range []string{"null", "{", "[]", `{"hooks":null}`, `{"hooks":{"AfterTool":"wrong"}}`} {
		home := t.TempDir()
		path := filepath.Join(home, ".gemini", "settings.json")
		fixture(t, path, original)
		if _, err := InstallHooks(SetupOptions{HomeDir: home, Agents: []string{"gemini-cli"}}); err == nil {
			t.Errorf("accepted %s", original)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != original {
			t.Fatal(string(data), err)
		}
	}
	home := t.TempDir()
	if _, err := InstallHooks(SetupOptions{HomeDir: home, Agents: []string{"cursor", "generic"}}); err == nil {
		t.Fatal("accepted generic")
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestManagedExtensions(t *testing.T) {
	for _, c := range []struct{ name, path string }{
		{"pi", ".pi/agent/extensions/lamel.ts"}, {"omp", ".omp/agent/extensions/lamel.ts"}, {"opencode", ".config/opencode/plugins/lamel.js"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, c.path)
			opts := SetupOptions{HomeDir: home, Agents: []string{c.name}, DryRun: true, LamelBin: `C:\with spaces\lamel.exe`}
			install := func(want string) SetupChange {
				t.Helper()
				changes, err := InstallHooks(opts)
				if err != nil || len(changes) != 1 || changes[0].Action != want || changes[0].ConfigPath != path {
					t.Fatalf("%+v %v", changes, err)
				}
				return changes[0]
			}
			preview := install("create").Preview
			if !strings.Contains(preview, strconv.Quote(opts.LamelBin)) || !strings.Contains(preview, `const LAMEL_MANAGED_EXTENSION = "lamel-managed-v1";`) {
				t.Fatal(preview)
			}
			if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
			opts.DryRun = false
			install("create")
			install("unchanged")
			data, err := os.ReadFile(path)
			if err != nil || string(data) != preview {
				t.Fatal(err)
			}
			opts.LamelBin = "changed"
			opts.DryRun = true
			updated := install("update").Preview
			data, err = os.ReadFile(path)
			if err != nil || string(data) != preview {
				t.Fatal(err)
			}
			opts.DryRun = false
			install("update")
			opts.DryRun = true
			if install("unchanged").Preview != updated {
				t.Fatal("update differs")
			}
			fixture(t, path, "custom")
			for _, dry := range []bool{true, false} {
				opts.DryRun = dry
				_, err := InstallHooks(opts)
				if err == nil || !strings.Contains(err.Error(), "existing unmanaged extension/plugin file") {
					t.Fatal(err)
				}
			}
			data, err = os.ReadFile(path)
			if err != nil || string(data) != "custom" {
				t.Fatal(err)
			}
			runExtension(t, c.name, preview)
		})
	}
}
func runExtension(t *testing.T, name, script string) {
	t.Helper()
	home := t.TempDir()
	if !strings.HasPrefix(script, "import { spawnSync } from \"node:child_process\";\n") {
		t.Error("generated script must start with the spawnSync import")
	}
	fixture(t, filepath.Join(home, "plugin.mjs"), script)
	fixture(t, filepath.Join(home, "check.mjs"), `import assert from "node:assert/strict";
import child from "node:child_process";
import { syncBuiltinESMExports } from "node:module";
const agent = process.argv[2];
const calls = [];
child.spawnSync = (bin,args,opts) => {
 calls.push({bin,args,opts,data:JSON.parse(opts.input)});
 throw Error("recorder unavailable");
};
syncBuiltinESMExports();
process.env.LAMEL_BIN = "override bin";
const plugin = await import("./plugin.mjs");
if (agent === "opencode") {
 assert.equal(plugin.default.server,plugin.LamelOpenCodePlugin);
 for (const ctx of [null, {}, {tool:{}}]) {
   const dispose = await plugin.default.setup(ctx);
   await dispose();
 }
 const registered = new Map();
 let signal;
 const dispose = await plugin.default.setup({
   location:{project:{directory:"project-dir"}},
   event:{async *subscribe(options) {
     signal = options.signal;
     yield {type:"session.step.started",data:{sessionID:"s",model:{id:"b",providerID:"a"}}};
     yield {type:"message.updated",data:{info:{sessionID:"other",modelID:"m",providerID:"p"}}};
   }},
   tool:{hook(name, fn) {
     registered.set(name,fn);
     return {dispose:()=>registered.delete(name)};
   }}
 });
 await new Promise(resolve => setImmediate(resolve));
 const event = {tool:"write",sessionID:"s",id:"tool-id",input:{filePath:"v2.txt"}};
 const result = {output:"updated",metadata:{files:[{file:"v2.txt"}]}};
 const before = registered.get("execute.before");
 const after = registered.get("execute.after");
 await before(event);
 await after({...event,status:"completed",result});
 await before({...event,sessionID:"other"});
 assert.equal(calls.pop().data.model,"p/m");
 for (const failure of [{status:"error"},{error:"failed"},{result:{error:"failed"}},{result:{metadata:{error:"failed"}}}]) {
   await after({...event,...failure});
 }
 await before({...event,tool:"read"});
 await after({...event,tool:"read",result});
 assert.deepEqual(calls.map(call=>call.args.at(-1)),["pre","post"]);
 const payload = {tool_name:"write",call_id:"tool-id",tool_input:event.input,session_id:"s",model:"a/b",cwd:"project-dir"};
 assert.deepEqual(calls[0].data,payload);
 assert.deepEqual(calls[1].data,{...payload,metadata:result.metadata});
 calls.length = 0;
 await dispose();
 assert.equal(signal.aborted,true);
 assert.equal(registered.size,0);
 const hooks = await plugin.default.server(null);
 await hooks.event({event:{type:"message.updated",properties:{info:{sessionID:"s",providerID:"a",modelID:"b"}}}});
 const input={sessionID:"s",callID:"id",tool:"edit"};
 await hooks["tool.execute.before"](input,{args:{path:"file"}});
 await hooks["chat.params"]({sessionID:"s",model:"m",provider:"p"},{});
 await hooks["tool.execute.after"](input,{metadata:{filePath:"other"}});
 assert.equal(calls[1].data.metadata.filePath,"other");
 await hooks["tool.execute.after"](input,{result:{success:false}});
 for (const [model, provider, want] of [["m",{id:"p"},"p/m"], ["q/m","p","q/m"], [{id:"q/m",providerID:"p"},null,"q/m"]]) {
   await hooks["chat.params"]({sessionID:"s",model,provider},{});
   await hooks["tool.execute.before"](input,{});
   assert.equal(calls.pop().data.model,want);
 }
 for (const tool of ["read","grep","ast_edit","hashline_edit"]) {
   const ignored={...input,tool};
   await hooks["tool.execute.before"](ignored,{});
   await hooks["tool.execute.after"](ignored,{});
 }
 for (const tool of ["bash","mcp__fs__write"]) {
   const before=calls.length;
   const tracked={...input,tool};
   await hooks["tool.execute.before"](tracked,{});
   await hooks["tool.execute.after"](tracked,{});
   assert.equal(calls.splice(before).length,2,tool);
 }
} else {
 const hooks={};
 plugin.default({on:(name,cb)=>hooks[name]=cb});
 const ctx={sessionManager:{getSessionId:()=>"s"},model:{provider:"a",id:"b"}};
 await hooks.tool_call({toolCallId:"id",toolName:"edit",input:{path:"file"}},ctx);
 ctx.model={provider:"p",id:"m"};
 await hooks.tool_result({toolCallId:"id"},ctx);
 await hooks.tool_result({toolCallId:"id",isError:true},ctx);
 for (const toolName of ["read","grep","bash","mcp__fs__write","AST_EDIT","HASHLINE_EDIT"]) {
   const before=calls.length;
   await hooks.tool_call({toolCallId:"extra",toolName,input:{path:"f"}},ctx);
   await hooks.tool_result({toolCallId:"extra"},ctx);
   const tracked=toolName==="bash" || toolName==="mcp__fs__write" || toolName==="AST_EDIT" || (toolName==="HASHLINE_EDIT" && agent==="omp");
   assert.equal(calls.splice(before).length,tracked ? 2 : 0,toolName);
 }
}
assert.equal(calls.length,2);
for (const [i,{bin,args,opts,data}] of calls.entries()){
 assert.equal(bin,"override bin");
 assert.deepEqual(args,["record","--adapter",agent,"--phase",i?"post":"pre"]);
 assert.equal(opts.timeout,5000);
 assert.deepEqual(opts.stdio,["pipe","ignore","ignore"]);
 assert.equal(data.session_id,"s");
 assert.equal(data.model,i?"p/m":"a/b");
 assert.equal(data.tool_input.path,"file");
 assert.equal(data.tool_name,"edit");
 assert.equal(data.cwd,process.cwd());
}`)
	cmd := exec.Command("node", "check.mjs", name)
	cmd.Dir = home
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

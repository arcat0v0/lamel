package adapter

import "strconv"

const extensionMarker = "lamel-managed-v1"

func extensionScript(agent, bin string) string {
	header := `import { spawnSync } from "node:child_process";
const LAMEL_MANAGED_EXTENSION = "` + extensionMarker + `";

const configuredBin = ` + strconv.Quote(bin) + `;
const adapter = ` + strconv.Quote(agent) + `;
const readOnlyTools = new Set([
  "read", "read_file", "view", "view_file", "view_file_outline", "view_code_item", "view_file_content",
  "grep", "grep_search", "ripgrep", "search", "search_files",
  "glob", "find", "find_by_name", "find_files",
  "ls", "list_dir", "list_directory", "list_files",
  "webfetch", "web_fetch", "websearch", "web_search", "search_web", "read_url_content", "fetch_url",
  "todoread", "todowrite", "todo_read", "todo_write",
  "askuserquestion", "ask_question", "question",
  "task", "agent", "subagent", "notebookread", "list_resources", "read_resource"
]);

function shouldTrackTool(name) {
  if (typeof name !== "string") return false;
  const lower = name.trim().toLowerCase();
  if (!lower || readOnlyTools.has(lower)) return false;
  if (lower === "hashline_edit" && adapter !== "omp") return false;
  if (lower === "ast_edit" && adapter === "opencode") return false;
  return true;
}

function remember(map, key, value) {
  if (!key) return;
  map.delete(key);
  map.set(key, value);
  if (map.size > 256) map.delete(map.keys().next().value);
}

function record(phase, payload) {
  try {
    spawnSync(process.env.LAMEL_BIN || configuredBin, ["record", "--adapter", adapter, "--phase", phase], {
      input: JSON.stringify(payload),
      timeout: 5000,
      stdio: ["pipe", "ignore", "ignore"],
      windowsHide: true
    });
  } catch {}
}

function modelName(model, provider) {
  const id = typeof model === "string" ? model : model?.modelID || model?.id;
  const owner = model?.providerID || model?.provider || (typeof provider === "string" ? provider : provider?.id);
  return owner && id && !id.includes("/") ? owner + "/" + id : id;
}
`
	if agent == "opencode" {
		return header + openCodePlugin
	}
	return header + piExtension
}

const piExtension = `
export default function (pi) {
  const calls = new Map();
  function capture(phase, ctx, call) {
    record(phase, {
      tool_name: call.toolName,
      tool_call_id: call.callId,
      tool_input: call.input,
      model: modelName(ctx?.model),
      session_id: ctx?.sessionManager?.getSessionId?.(),
      cwd: ctx?.cwd || process.cwd()
    });
  }
  pi.on("tool_call", (event, ctx) => {
    try {
      if (!shouldTrackTool(event?.toolName)) return;
      const call = { toolName: event?.toolName, callId: event?.toolCallId, input: event?.input };
      remember(calls, event?.toolCallId, call);
      capture("pre", ctx, call);
    } catch {}
  });
  pi.on("tool_result", (event, ctx) => {
    try {
      const call = calls.get(event?.toolCallId);
      calls.delete(event?.toolCallId);
      const toolName = event?.toolName || call?.toolName;
      if (event?.isError === true || !shouldTrackTool(toolName)) return;
      capture("post", ctx, {
        toolName,
        callId: event?.toolCallId || call?.callId,
        input: event?.input || call?.input
      });
    } catch {}
  });
}
`

const openCodePlugin = `
export const LamelOpenCodePlugin = async (ctx) => {
  const calls = new Map();
  const modelBySession = new Map();
  function callKey(input) {
    if (input?.callID) return JSON.stringify([input.sessionID, input.callID]);
  }
  function capture(phase, input, args, metadata) {
    record(phase, {
      tool_name: input?.tool,
      call_id: input?.callID,
      tool_input: args,
      metadata,
      session_id: input?.sessionID,
      model: modelBySession.get(input?.sessionID),
      cwd: ctx?.worktree || ctx?.directory || process.cwd()
    });
  }
  return {
    event: async (payload) => {
      try {
        const event = payload?.event;
        if (event?.type !== "message.updated") return;
        const info = event.properties?.info;
        const model = modelName(info?.model || { modelID: info?.modelID, providerID: info?.providerID });
        if (model) remember(modelBySession, info?.sessionID, model);
      } catch {}
    },
    "chat.params": async (input) => {
      try {
        const model = modelName(input?.model, input?.provider);
        if (model) remember(modelBySession, input?.sessionID, model);
      } catch {}
    },
    "tool.execute.before": async (input, output) => {
      try {
        if (!shouldTrackTool(input?.tool)) return;
        const args = output?.args || input?.args || {};
        remember(calls, callKey(input), args);
        capture("pre", input, args);
      } catch {}
    },
    "tool.execute.after": async (input, output) => {
      try {
        if (!shouldTrackTool(input?.tool)) return;
        const key = callKey(input);
        const args = calls.get(key) || input?.args || {};
        calls.delete(key);
        if (output?.metadata?.error || output?.error || output?.result?.success === false) return;
        capture("post", input, args, output?.metadata);
      } catch {}
    }
  };
};

async function setupOpenCode2(ctx) {
  if (!ctx || typeof ctx.tool?.hook !== "function") return async () => {};
  const cwd = ctx.location?.directory || ctx.location?.project?.directory || process.cwd();
  const controller = new AbortController();
  const modelBySession = new Map();
  async function trackModels() {
    const events = await ctx.event?.subscribe?.({ signal: controller.signal });
    if (!events) return;
    for await (const event of events) {
      let info;
      if (event?.type === "session.step.started") info = event.data;
      if (event?.type === "message.updated") info = event.data?.info || event.properties?.info;
      const model = modelName(info?.model || info?.modelID, info?.providerID);
      if (model) remember(modelBySession, info?.sessionID, model);
    }
  }
  void trackModels().catch(() => {});
  function capture(phase, event, metadata) {
    record(phase, {
      tool_name: event.tool,
      call_id: event.id,
      tool_input: event.input || {},
      session_id: event.sessionID,
      model: modelBySession.get(event.sessionID),
      metadata,
      cwd
    });
  }
  let beforeReg, afterReg;
  async function dispose() {
    controller.abort();
    try { await beforeReg?.dispose?.(); } catch {}
    try { await afterReg?.dispose?.(); } catch {}
  }
  try {
    beforeReg = await ctx.tool.hook("execute.before", async (event) => {
      try {
        if (shouldTrackTool(event?.tool)) capture("pre", event);
      } catch {}
    });
    afterReg = await ctx.tool.hook("execute.after", async (event) => {
      try {
        if (!shouldTrackTool(event?.tool)) return;
        if ((event.status && event.status !== "completed") || event.error || event.result?.error || event.result?.metadata?.error) return;
        capture("post", event, event.result?.metadata);
      } catch {}
    });
  } catch (error) {
    await dispose();
    throw error;
  }
  return dispose;
}

export default { id: "lamel-attribution", server: LamelOpenCodePlugin, setup: setupOpenCode2 };
`

import { SessionManager } from "@earendil-works/pi-coding-agent";
import { lstatSync, readFileSync, writeFileSync, renameSync } from "node:fs";
import { join, basename, isAbsolute } from "node:path";

const clip = (s, n) => Array.from(s ?? "").slice(0, n).join("");
const clean = s => clip((s ?? "").replace(/[\u0000-\u001f\u007f]/g, " ").trim(), 80);
const label = m => `${m.provider}/${m.id}`;

export default function (pi) {
  let pending;
  pi.on("agent_settled", (event, ctx) => {
    if (!pending) return;
    const { finish, leaf, prompt } = pending;
    pending = undefined;
    if (event.aborted) return finish("Pi stopped before completing the reply.");
    const branch = ctx.sessionManager.getBranch();
    const i = leaf == null ? -1 : branch.findIndex(e => e.id === leaf);
    if (leaf != null && i < 0) return finish("Pi changed session branches; no reply was forwarded.");
    const messages = branch.slice(i + 1).filter(e => e.type === "message").map(e => e.message);
    const users = messages.filter(m => m.role === "user");
    const userText = m => typeof m.content === "string" ? m.content : m.content.filter(b => b.type === "text").map(b => b.text).join("\n");
    const last = messages.filter(m => m.role === "assistant").at(-1);
    if (users.length !== 1 || userText(users[0]).trim() !== prompt || last?.stopReason !== "stop") {
      return finish("Pi settled, but no final reply could be matched to this prompt.");
    }
    finish(last.content.filter(b => b.type === "text").map(b => b.text).join("\n\n").trim() || "Pi returned no text.");
  });

  pi.registerCommand("telegram-bridge", {
    description: "Local control endpoint for the Herdr Telegram bridge",
    handler: async (arg, ctx) => {
      if (!/^[A-Za-z0-9_-]{1,2048}$/.test(arg)) return;
      const dir = Buffer.from(arg, "base64url").toString("utf8");
      if (!isAbsolute(dir) || !/^herdr-tg-[0-9]+$/.test(basename(dir))) return;
      let req;
      try {
        const info = lstatSync(dir);
        if (!info.isDirectory() || info.uid !== process.getuid() || (info.mode & 0o077)) return;
        req = JSON.parse(readFileSync(join(dir, "request.json"), "utf8"));
        if (typeof req.op !== "string" || typeof req.arg !== "string") return;
      } catch { return; }

      const finish = text => {
        try {
          writeFileSync(join(dir, "response.tmp"), JSON.stringify({text: clip(text, 3800)}), {flag:"wx",mode:0o600});
          renameSync(join(dir, "response.tmp"), join(dir, "response.json"));
        } catch { /* Bridge may already have timed out. */ }
      };
      if (!ctx.isIdle() || pending) return finish("Pi is busy. Nothing was submitted.");
      try {
        switch (req.op) {
        case "prompt":
          if (!req.arg || req.arg.startsWith("/") || req.arg.length > 8000) return finish("Invalid prompt.");
          pending = {finish, leaf:ctx.sessionManager.getLeafId(), prompt:req.arg};
          pi.sendUserMessage(req.arg);
          return;
        case "new":
        case "reset": {
          const {cancelled} = await ctx.newSession();
          return finish(cancelled ? "Pi cancelled the session change." : "Started a new Pi session. Previous history is saved.");
        }
        case "resume": {
          const sessions = (await SessionManager.list(ctx.cwd, ctx.sessionManager.getSessionDir()))
            .filter(s => s.id !== ctx.sessionManager.getSessionId());
          if (!req.arg) {
            return finish(sessions.length ? "Resume with /resume <session ID>:\n" + sessions.slice(0, 8).map(s => `${s.id}  ${clean(s.name || s.firstMessage)}`).join("\n") : "No other Pi sessions for this project.");
          }
          const selected = sessions.find(s => s.id === req.arg);
          if (!selected) return finish("Session not found. Use /resume to list sessions for this project.");
          const {cancelled} = await ctx.switchSession(selected.path);
          return finish(cancelled ? "Pi cancelled the session change." : "Resumed Pi session " + selected.id + ".");
        }
        case "model": {
          if (!req.arg) return finish((ctx.model ? "Current model: " + label(ctx.model) : "No model selected.") + "\nUse /model list or /model provider/model-id.");
          const models = ctx.scopedModels.length ? ctx.scopedModels.map(e => e.model) : await ctx.modelRegistry.getAvailable();
          if (req.arg === "list") return finish("Available models (up to 35):\n" + models.slice(0, 35).map(label).join("\n"));
          const model = models.find(m => label(m) === req.arg);
          if (!model) return finish("Model unavailable. Use /model list.");
          return finish(await pi.setModel(model) ? "Model set to " + label(model) + "." : "Pi could not select that model. Check provider authentication.");
        }
        case "usage": {
          let input=0, output=0, cacheRead=0, cacheWrite=0, cost=0, calls=0;
          for (const e of ctx.sessionManager.getBranch()) {
            if (e.type !== "message" || e.message.role !== "assistant" || !e.message.usage) continue;
            const u=e.message.usage;
            calls++; input+=u.input||0; output+=u.output||0; cacheRead+=u.cacheRead||0; cacheWrite+=u.cacheWrite||0; cost+=u.cost?.total||0;
          }
          return finish(`Pi usage (active session branch)\nAssistant calls: ${calls}\nInput tokens: ${input}\nOutput tokens: ${output}\nCache read/write: ${cacheRead} / ${cacheWrite}\nEstimated cost: $${cost.toFixed(4)}`);
        }
        default: return finish("Unsupported bridge command.");
        }
      } catch {
        if (req.op === "prompt") pending = undefined;
        finish("Pi could not complete that request. Check the Herdr pane.");
      }
    },
  });
}

// DSC 桌面版页面：把 TUI 已有的功能集合以简约布局呈现。
//
// 宿主（Go）负责全部业务：启动装配、模型流式调用、工具执行、会话/记忆/压缩、
// 提问通道与后台/定时任务；页面只做呈现与发起调用：
//   - Dsc.*（src/mygo.ts 生成的类型化客户端）调用宿主 RPC；
//   - events.dscState / dscFrame / dscAsk / dscAskClosed / dscNotice 接收宿主推送。

import { currentWindow, isMyGo, onFileDrop } from "mygo-runtime";
import { Dsc, events } from "./mygo";
import type {
  AskAnswerItem,
  AskPrompt,
  CronDto,
  Frame,
  HistoryMessage,
  HostNotice,
  HostState,
  JobDto,
  PluginDto,
  ProjectDto,
} from "./mygo";
import "./style.css";
import "katex/dist/katex.min.css";
import { LiveMarkdown, renderMarkdownHTML } from "./markdown";

// ===== 元素引用 =====

function el<T extends HTMLElement>(id: string): T {
  const e = document.getElementById(id);
  if (!e) throw new Error("missing element: #" + id);
  return e as T;
}

const view = el<HTMLElement>("view");
const messages = el<HTMLElement>("messages");
const hero = el<HTMLElement>("hero");
const heroTitle = el<HTMLElement>("hero-title");
const heroSub = el<HTMLElement>("hero-sub");
const inputEl = el<HTMLTextAreaElement>("input");
const btnSend = el<HTMLButtonElement>("btn-send");
const btnStop = el<HTMLButtonElement>("btn-stop");
const btnPlan = el<HTMLButtonElement>("btn-plan");
const btnNew = el<HTMLButtonElement>("btn-new");
const selMode = el<HTMLSelectElement>("sel-mode");
const selSandbox = el<HTMLSelectElement>("sel-sandbox");
const selApproval = el<HTMLSelectElement>("sel-approval");
const selEffort = el<HTMLSelectElement>("sel-effort");
const sessionsEl = el<HTMLElement>("sessions");
const sessionTitle = el<HTMLElement>("session-title");
const planBadge = el<HTMLElement>("plan-badge");
const busyBadge = el<HTMLElement>("busy-badge");
const topMetrics = el<HTMLElement>("top-metrics");
const meterFill = el<HTMLElement>("meter-fill");
const meterText = el<HTMLElement>("meter-text");
const modelNameEl = el<HTMLElement>("model-name");
const suggestEl = el<HTMLElement>("suggest");
const todoPanel = el<HTMLElement>("todo-panel");
const sidebar = el<HTMLElement>("sidebar");
const backdrop = el<HTMLElement>("backdrop");
const statusDot = el<HTMLElement>("status-dot");
const sideStatus = el<HTMLElement>("side-status");
const btnTheme = el<HTMLButtonElement>("btn-theme");
const btnMenu = el<HTMLButtonElement>("btn-menu");
const btnSidebarClose = el<HTMLButtonElement>("btn-sidebar-close");
const projectSwitch = el<HTMLButtonElement>("project-switch");
const projectNameEl = el<HTMLElement>("project-name");
const projectPathEl = el<HTMLElement>("project-path");
const projectMenu = el<HTMLElement>("project-menu");

// ===== 主题 / 侧栏抽屉 =====

type ThemeName = "dark" | "light";
const THEME_KEY = "dsc-theme";

function currentTheme(): ThemeName {
  return document.documentElement.dataset.theme === "light" ? "light" : "dark";
}

function applyTheme(theme: ThemeName): void {
  document.documentElement.dataset.theme = theme;
  btnTheme.textContent = theme === "dark" ? "☀" : "☾";
  btnTheme.title = theme === "dark" ? "切换到浅色主题" : "切换到深色主题";
  try {
    localStorage.setItem(THEME_KEY, theme);
  } catch {
    /* 存储不可用时忽略，仅当前会话生效 */
  }
}

function initTheme(): void {
  let saved: string | null = null;
  try {
    saved = localStorage.getItem(THEME_KEY);
  } catch {
    /* 忽略 */
  }
  // 未显式选择过时跟随系统（与窗口 BackgroundColor 的 light-dark 一致），否则沿用上次选择。
  const prefersLight = window.matchMedia?.("(prefers-color-scheme: light)").matches ?? false;
  applyTheme(saved === "light" || (saved !== "dark" && prefersLight) ? "light" : "dark");
}

function setSidebarOpen(open: boolean): void {
  sidebar.classList.toggle("open", open);
  backdrop.classList.toggle("hidden", !open);
}

function updateStatus(st: HostState | null): void {
  let state: "ready" | "busy" | "error" = "busy";
  let text = "启动中";
  if (bootError && !st) {
    state = "error";
    text = "未连接";
  } else if (!st || !st.ready) {
    state = "busy";
    text = "启动中";
  } else if (st.switching) {
    state = "busy";
    text = "切换项目中";
  } else if (st.error) {
    state = "error";
    text = "启动异常";
  } else if (st.busy) {
    state = "busy";
    text = "运行中";
  } else {
    state = "ready";
    text = "就绪";
  }
  statusDot.dataset.state = state;
  sideStatus.textContent = text;
  sideStatus.title = st?.error || text;
}

// ===== 页面状态 =====

let host: HostState | null = null;
let bootError = "";
let prevSessionId = "";
let prevProjectId = "";
let prevReady = false;
let historyToken = 0;

let usedTokens = 0;
let currentTurn = 0;
let currentStep = 0;
let decodeTps = 0;
let startTps = 0;
let usagePrompt = 0;
let usageCacheRead = 0;

let pinnedToBottom = true;
let scrollScheduled = false;

let activeAssistant: { block: HTMLElement; live: LiveMarkdown } | null = null;
let activeReasoning: { box: HTMLDetailsElement; body: HTMLElement; finalized: boolean } | null = null;
let pendingTools: ToolHandle[] = [];
let lastToolArgs = "";
let lastHistoryCall: ToolHandle | null = null;
let lastWakeTurn = -1;

let activeAsk: AskPrompt | null = null;
let askStates: AskFormState[] = [];
let panelOpen = false;

let todoRaw = "";

// ===== 小工具 =====

function div(className = ""): HTMLElement {
  const d = document.createElement("div");
  if (className) d.className = className;
  return d;
}

function divText(className: string, text: string): HTMLElement {
  const d = div(className);
  d.textContent = text;
  return d;
}

function button(label: string, className: string): HTMLButtonElement {
  const b = document.createElement("button");
  b.type = "button";
  b.className = className;
  b.textContent = label;
  return b;
}

function inputField(className: string, placeholder: string): HTMLInputElement {
  const i = document.createElement("input");
  i.className = className;
  i.placeholder = placeholder;
  i.spellcheck = false;
  return i;
}

function errText(e: unknown): string {
  if (e instanceof Error) return e.message;
  return String(e);
}

function singleLine(s: string): string {
  const t = s.replace(/\s+/g, " ").trim();
  return t.length > 200 ? t.slice(0, 199) + "…" : t;
}

function shortTokens(n: number): string {
  if (n < 1024) return String(Math.max(0, Math.round(n)));
  if (n < 1024 * 1024) {
    const k = n / 1024;
    return (k < 100 ? k.toFixed(1) : k.toFixed(0)) + "K";
  }
  return (n / (1024 * 1024)).toFixed(2) + "M";
}

function fmtTps(v: number): string {
  return v >= 10 ? String(Math.round(v)) : v.toFixed(1);
}

function humanBytes(n: number): string {
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + " MB";
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(1) + " KB";
  return n + " B";
}

function basename(p: string): string {
  const parts = p.split(/[\\/]+/).filter(Boolean);
  const last = parts[parts.length - 1];
  return last || p;
}

function formatTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

function humanDuration(fromIso?: string): string {
  if (!fromIso) return "";
  const t = new Date(fromIso).getTime();
  if (Number.isNaN(t)) return "";
  const sec = Math.max(0, Math.round((Date.now() - t) / 1000));
  if (sec < 60) return sec + " 秒";
  if (sec < 3600) return Math.floor(sec / 60) + " 分 " + (sec % 60) + " 秒";
  return Math.floor(sec / 3600) + " 小时 " + Math.floor((sec % 3600) / 60) + " 分";
}

function splitArgs(s: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quote = "";
  let has = false;
  for (let i = 0; i < s.length; i++) {
    const ch = s[i] ?? "";
    if (quote) {
      if (ch === quote) quote = "";
      else cur += ch;
      has = true;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      has = true;
      continue;
    }
    if (/\s/.test(ch)) {
      if (has) {
        out.push(cur);
        cur = "";
        has = false;
      }
      continue;
    }
    cur += ch;
    has = true;
  }
  if (has) out.push(cur);
  return out;
}

// ===== 滚动 =====

view.addEventListener("scroll", () => {
  pinnedToBottom = view.scrollHeight - view.scrollTop - view.clientHeight < 60;
});

function scrollToBottomIfPinned(): void {
  if (!pinnedToBottom || scrollScheduled) return;
  scrollScheduled = true;
  requestAnimationFrame(() => {
    scrollScheduled = false;
    if (pinnedToBottom) view.scrollTop = view.scrollHeight;
  });
}

// ===== 消息块 =====

function updateHero(): void {
  const empty = messages.childElementCount === 0;
  if (!empty) {
    hero.classList.add("hidden");
    return;
  }
  hero.classList.remove("hidden");
  hero.classList.remove("error");
  if (bootError && !host) {
    hero.classList.add("error");
    heroTitle.textContent = "DSC.";
    heroSub.textContent = bootError;
    return;
  }
  if (!host || !host.ready) {
    heroTitle.textContent = "DSC.";
    heroSub.textContent = "正在启动 · 探测模型服务并拉起插件进程";
    return;
  }
  if (host.error) {
    hero.classList.add("error");
    heroTitle.textContent = "DSC.";
    heroSub.textContent = host.error;
    return;
  }
  heroTitle.textContent = "DSC.";
  heroSub.textContent = host.workspaceRoot
    ? "工作区 · " + host.workspaceRoot
    : "桌面版 · 与 TUI 同一套内核：模型、工具、记忆与压缩都在宿主里。";
}

function appendBlock(node: HTMLElement): void {
  messages.append(node);
  updateHero();
  scrollToBottomIfPinned();
}

function clearBlocks(): void {
  messages.replaceChildren();
  activeAssistant?.live.cancel();
  activeAssistant = null;
  activeReasoning = null;
  pendingTools = [];
  lastHistoryCall = null;
  lastToolArgs = "";
  lastWakeTurn = -1;
  renderTodo("");
  updateHero();
}

// ===== 用户气泡 =====

function appendUser(text: string): HTMLElement {
  closeStreamBlocks();
  const root = div("msg-user");
  const bubble = div("bubble");
  bubble.textContent = text;
  root.append(bubble);
  appendBlock(root);
  return root;
}

function addUserTag(root: HTMLElement, text: string, cls = ""): void {
  let tags = root.querySelector<HTMLElement>(".tags");
  if (!tags) {
    tags = div("tags");
    root.append(tags);
  }
  tags.append(divText("tag" + (cls ? " " + cls : ""), text));
}

// ===== 正文 Markdown 与公式渲染（markdown.ts，移植自 seppia-kvmem WEB UI） =====

function renderMarkdown(container: HTMLElement, raw: string): void {
  container.innerHTML = raw ? renderMarkdownHTML(raw) : "";
}

// ===== 代码块复制（事件委托，消息重渲染后无需重新绑定） =====

function legacyCopy(text: string): boolean {
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.setAttribute("readonly", "");
  ta.style.position = "fixed";
  ta.style.opacity = "0";
  document.body.append(ta);
  ta.select();
  let ok = false;
  try {
    ok = document.execCommand("copy");
  } catch {
    ok = false;
  }
  ta.remove();
  return ok;
}

function copyText(text: string): Promise<boolean> {
  if (navigator.clipboard?.writeText) {
    return navigator.clipboard.writeText(text).then(
      () => true,
      () => legacyCopy(text),
    );
  }
  return Promise.resolve(legacyCopy(text));
}

messages.addEventListener("click", (ev) => {
  const btn = (ev.target as HTMLElement | null)?.closest<HTMLButtonElement>(".code-copy");
  if (!btn) return;
  const pre = btn.closest(".code-wrap")?.querySelector("pre");
  if (!pre) return;
  const label = btn.querySelector("span") ?? btn;
  const original = label.textContent ?? "复制";
  void copyText(pre.textContent ?? "").then((ok) => {
    label.textContent = ok ? "已复制" : "复制失败";
    btn.classList.toggle("ok", ok);
    window.setTimeout(() => {
      label.textContent = original;
      btn.classList.remove("ok");
    }, 1400);
  });
});


// ===== 助手文本流 =====

function finalizeAssistant(): void {
  if (!activeAssistant) return;
  const a = activeAssistant;
  activeAssistant = null;
  a.live.finish();
  scrollToBottomIfPinned();
}

function appendAssistantDelta(delta: string): void {
  if (!delta) return;
  finalizeReasoning();
  if (!activeAssistant) {
    const block = div("msg-assistant");
    appendBlock(block);
    activeAssistant = { block, live: new LiveMarkdown(block, scrollToBottomIfPinned) };
  }
  activeAssistant.live.append(delta);
  scrollToBottomIfPinned();
}

function appendHistoryAssistant(text: string): void {
  if (!text.trim()) return;
  const block = div("msg-assistant");
  renderMarkdown(block, text);
  appendBlock(block);
}

// ===== 思考块 =====

function finalizeReasoning(): void {
  if (!activeReasoning) return;
  const r = activeReasoning;
  activeReasoning = null;
  if (!r.finalized) {
    r.finalized = true;
    r.box.open = false;
    // 流式期间思考区内部是自动跟底的，折叠后再展开应从开头读起。
    r.body.scrollTop = 0;
  }
}

function appendReasoningDelta(delta: string): void {
  if (!delta) return;
  if (!activeReasoning) {
    const box = document.createElement("details");
    box.className = "reasoning";
    box.open = true;
    const sum = document.createElement("summary");
    sum.textContent = "思考过程";
    const body = div("reasoning-body");
    box.append(sum, body);
    appendBlock(box);
    activeReasoning = { box, body, finalized: false };
  }
  const body = activeReasoning.body;
  // 超过 max-height 后内部滚动：贴底时跟随最新思考，用户手动上翻则不打扰。
  const stick = body.scrollHeight - body.scrollTop - body.clientHeight < 24;
  body.textContent += delta;
  if (stick) body.scrollTop = body.scrollHeight;
  scrollToBottomIfPinned();
}

function closeStreamBlocks(): void {
  finalizeAssistant();
  finalizeReasoning();
}

// ===== 工具卡 =====

interface ToolHandle {
  name: string;
  args: string;
  el: HTMLElement;
  settled: boolean;
  setResult(text: string, isErr: boolean): void;
}

function toolExitNonZero(content: string): boolean {
  const marker = "[exit_code: ";
  const i = content.lastIndexOf(marker);
  if (i < 0) return false;
  const rest = content.slice(i + marker.length);
  const end = rest.indexOf("]");
  if (end < 0) return false;
  return rest.slice(0, end).trim() !== "0";
}

function createToolCard(name: string, args: string): ToolHandle {
  const card = div("tool-card pending");
  const head = div("tool-head");
  const dot = div("tool-dot");
  const nm = divText("tool-name", name || "tool");
  const ar = divText("tool-args", singleLine(args));
  if (args) ar.title = args;
  head.append(dot, nm, ar);
  card.append(head);
  appendBlock(card);
  const handle: ToolHandle = {
    name,
    args,
    el: card,
    settled: false,
    setResult(text: string, isErr: boolean) {
      handle.settled = true;
      card.classList.remove("pending");
      card.classList.add(isErr ? "error" : "ok");
      const existing = card.querySelector(".tool-result");
      if (existing) existing.remove();
      const moreExisting = card.querySelector(".tool-more");
      if (moreExisting) moreExisting.remove();
      const pre = document.createElement("pre");
      pre.className = "tool-result" + (isErr ? " error" : "");
      pre.textContent = text;
      card.append(pre);
      const lineCount = text.split("\n").length;
      if (text.length > 1400 || lineCount > 16) {
        const btn = button(`显示全部（共 ${lineCount} 行）`, "tool-more");
        btn.addEventListener("click", () => {
          const expanded = card.classList.toggle("expanded");
          btn.textContent = expanded ? "收起" : `显示全部（共 ${lineCount} 行）`;
        });
        card.append(btn);
      }
      scrollToBottomIfPinned();
    },
  };
  return handle;
}

function findPendingTool(name: string, args: string): ToolHandle | null {
  for (let i = pendingTools.length - 1; i >= 0; i--) {
    const p = pendingTools[i];
    if (!p || p.settled) continue;
    if (!name) return p;
    if (p.name !== name) continue;
    if (args && p.args && p.args !== args) continue;
    return p;
  }
  for (let i = pendingTools.length - 1; i >= 0; i--) {
    const p = pendingTools[i];
    if (p && !p.settled && (!name || p.name === name)) return p;
  }
  return null;
}

function handleToolFrame(f: Frame): void {
  const name = f.toolName ?? "";
  const resultText = f.toolResult ?? "";
  const errTextVal = f.error ?? "";
  const hasResult = resultText !== "" || errTextVal !== "";
  if (!name && !hasResult) {
    const out = (f.output ?? "").trim();
    if (out) appendSysInline(out);
    return;
  }
  if (!hasResult) {
    closeStreamBlocks();
    const args = f.toolArgs ?? "";
    lastToolArgs = args;
    pendingTools.push(createToolCard(name, args));
    return;
  }
  closeStreamBlocks();
  const isErr = errTextVal !== "" || toolExitNonZero(resultText);
  const text = resultText || errTextVal;
  let h = findPendingTool(name, f.toolArgs ?? "");
  if (!h) h = createToolCard(name || "tool", f.toolArgs || lastToolArgs);
  h.setResult(text, isErr);
}

// ===== 系统消息 / 通知 =====

function appendSystem(text: string, isErr = false): void {
  closeStreamBlocks();
  const d = div("sys-block" + (isErr ? " error" : ""));
  d.textContent = text.replace(/\r\n?/g, "\n");
  appendBlock(d);
}

function appendSysInline(text: string): void {
  const d = divText("sys-inline", text);
  appendBlock(d);
}

function appendNotice(n: HostNotice): void {
  const box = div("notice-block");
  box.append(divText("notice-title", n.title));
  if (n.text) box.append(divText("notice-text", n.text));
  appendBlock(box);
}

// ===== 待办面板 =====

interface TodoItem {
  content: string;
  status: string;
}

function renderTodo(raw: string): void {
  todoRaw = raw;
  if (!raw) {
    todoPanel.classList.add("hidden");
    todoPanel.replaceChildren();
    return;
  }
  let todos: TodoItem[] = [];
  try {
    const parsed = JSON.parse(raw) as { todos?: TodoItem[] };
    if (Array.isArray(parsed.todos)) todos = parsed.todos;
  } catch {
    todos = [];
  }
  if (!todos.length) {
    todoPanel.classList.add("hidden");
    todoPanel.replaceChildren();
    return;
  }
  const done = todos.filter((t) => t.status === "completed").length;
  if (done === todos.length) {
    todoPanel.classList.add("hidden");
    todoPanel.replaceChildren();
    return;
  }
  const head = div("todo-head");
  head.append(divText("title", "待办"), divText("count", `${done}/${todos.length}`));
  const frag = document.createDocumentFragment();
  frag.append(head);
  for (const t of todos) {
    const row = div("todo-item " + (t.status === "in_progress" ? "in_progress" : t.status === "completed" ? "completed" : "pending"));
    const mark = t.status === "completed" ? "✔" : t.status === "in_progress" ? "▶" : "○";
    row.append(divText("mark", mark), divText("text", singleLine(t.content)));
    frag.append(row);
  }
  todoPanel.replaceChildren(frag);
  todoPanel.classList.remove("hidden");
}

// ===== 指标渲染 =====

function renderMeter(): void {
  const win = host?.contextWindow ?? 0;
  if (win <= 0) {
    meterText.textContent = usedTokens > 0 ? shortTokens(usedTokens) : "—";
    meterFill.style.width = "0%";
    meterFill.dataset.empty = "1";
    meterFill.dataset.level = "normal";
    meterFill.classList.remove("warn", "danger");
    return;
  }
  const pct = Math.max(0, Math.min(100, (usedTokens / win) * 100));
  meterFill.style.width = pct.toFixed(1) + "%";
  meterFill.dataset.empty = pct <= 0 ? "1" : "0";
  const level = pct >= 90 ? "danger" : pct >= 70 ? "warn" : "normal";
  meterFill.dataset.level = level;
  meterFill.classList.toggle("warn", level === "warn");
  meterFill.classList.toggle("danger", level === "danger");
  meterText.textContent = `${shortTokens(usedTokens)} / ${shortTokens(win)}（${pct.toFixed(0)}%）`;
}

function renderMetrics(): void {
  const parts: string[] = [];
  if (currentTurn > 0 || currentStep > 0) parts.push(`${currentTurn} 轮 ${currentStep} 步`);
  if (decodeTps > 0) {
    parts.push(`每秒 ${fmtTps(decodeTps)} 词元`);
    if (startTps > 0) parts.push(`初速 ${fmtTps(startTps)} 词元`);
  }
  if (usagePrompt > 0) {
    const pct = Math.max(0, Math.min(100, (usageCacheRead / usagePrompt) * 100));
    parts.push(`缓存命中 ${pct.toFixed(0)}%`);
  }
  topMetrics.textContent = parts.join(" · ");
}

// ===== 状态应用 =====

let modesSig = "";

function applyState(st: HostState): void {
  const prev = host;
  host = st;

  if (st.usedTokens > 0) usedTokens = st.usedTokens;
  if (st.contextWindow > 0 && usedTokens > st.contextWindow) usedTokens = st.contextWindow;
  if (st.turn > 0) currentTurn = st.turn;
  if (st.step > 0) currentStep = st.step;

  applySidebar(st);
  applyControls(st);
  renderMeter();
  renderMetrics();
  updateStatus(st);
  updateHero();

  const becameReady = st.ready && !prevReady;
  prevReady = st.ready;

  if (st.ready && !st.error) {
    const projectChanged = st.activeProjectId !== prevProjectId;
    prevProjectId = st.activeProjectId;
    if (projectChanged || st.sessionId !== prevSessionId || (becameReady && messages.childElementCount === 0)) {
      prevSessionId = st.sessionId;
      currentTurn = st.turn;
      currentStep = st.step;
      decodeTps = 0;
      startTps = 0;
      usagePrompt = 0;
      usageCacheRead = 0;
      usedTokens = st.usedTokens;
      clearBlocks();
      renderMeter();
      renderMetrics();
      void loadHistory();
    } else if (prev && prev.sessionId === st.sessionId && prev.ready === st.ready) {
      // 同一会话的状态刷新（回合开始/结束等）：无需重载历史。
    }
  }
  void prev;
}

function renderProjectMenu(st: HostState): void {
  projectMenu.replaceChildren();
  const list = st.projects ?? [];
  if (!list.length) {
    projectMenu.append(divText("project-menu-empty", "暂无项目"));
  }
  for (const p of list) {
    const item = div(
      "project-menu-item" +
        (p.current ? " current" : "") +
        (p.available ? "" : " unavailable"),
    );
    const main = div("project-menu-main");
    main.append(divText("project-menu-name", p.name || p.path));
    main.append(divText("project-menu-path mono-num", p.path));
    item.append(main);
    if (!p.available) {
      item.append(divText("state-tag disabled", "路径不存在"));
    } else if (p.current) {
      item.append(divText("project-menu-check", "✓"));
    } else {
      item.addEventListener("click", () => {
        projectMenu.classList.add("hidden");
        setSidebarOpen(false);
        void Dsc.openProject(p.id).catch((e) => pushToast("切换项目失败", errText(e), true));
      });
    }
    projectMenu.append(item);
  }
  projectMenu.append(div("project-menu-sep"));
  const openBtn = button("打开文件夹…", "project-menu-action");
  openBtn.addEventListener("click", () => {
    projectMenu.classList.add("hidden");
    void pickAndOpenProject();
  });
  const manageBtn = button("管理项目…", "project-menu-action");
  manageBtn.addEventListener("click", () => {
    projectMenu.classList.add("hidden");
    setSidebarOpen(false);
    openPanel("项目管理", buildProjectsPanel);
  });
  projectMenu.append(openBtn, manageBtn);
}

async function pickAndOpenProject(): Promise<void> {
  try {
    const path = await Dsc.pickProjectFolder();
    if (!path) return;
    const proj = await Dsc.createProject(path);
    await Dsc.openProject(proj.id);
  } catch (e) {
    pushToast("打开项目失败", errText(e), true);
  }
}

function applySidebar(st: HostState): void {  const current = st.projects?.find((p) => p.id === st.activeProjectId);
  projectNameEl.textContent = current?.name || (st.workspaceRoot ? basename(st.workspaceRoot) : "—");
  projectPathEl.textContent = current?.path || st.workspaceRoot || "";
  projectPathEl.title = projectPathEl.textContent;
  renderProjectMenu(st);

  modelNameEl.textContent = st.modelName || "—";

  sessionTitle.textContent = st.sessionId ? "会话 · " + st.sessionId : "会话";

  // 模式下拉：只在模式集合变化时重建 options，避免打断用户操作。
  const sig = st.modes.map((m) => m.name).join("|");
  if (sig !== modesSig) {
    modesSig = sig;
    selMode.replaceChildren();
    for (const m of st.modes) {
      const opt = document.createElement("option");
      opt.value = m.name;
      opt.textContent = m.name;
      opt.title = m.hint;
      selMode.append(opt);
    }
  }
  if (st.mode) selMode.value = st.mode;

  // 会话列表
  el("session-count").textContent = st.sessions.length ? String(st.sessions.length) : "";
  sessionsEl.replaceChildren();
  if (!st.sessions.length) {
    sessionsEl.append(divText("session-empty", "暂无会话"));
  } else {
    for (const s of st.sessions) {
      const item = div("session-item" + (s.id === st.sessionId ? " current" : ""));
      item.title = s.id;
      item.append(divText("session-id", s.id));
      if (s.preview) item.append(divText("session-preview", s.preview));
      item.addEventListener("click", () => {
        setSidebarOpen(false);
        if (s.id === st.sessionId) return;
        void Dsc.switchSession(s.id).catch((e) => pushToast("切换会话失败", errText(e), true));
      });
      if (s.id !== st.sessionId) {
        const del = button("✕", "session-del");
        del.title = "删除会话";
        del.addEventListener("click", (ev) => {
          ev.stopPropagation();
          if (!window.confirm(`删除会话 ${s.id}？此操作不可恢复。`)) return;
          void Dsc.deleteSession(s.id).catch((e) => pushToast("删除会话失败", errText(e), true));
        });
        item.append(del);
      }
      sessionsEl.append(item);
    }
  }
}

function applyControls(st: HostState): void {
  const ready = st.ready && !st.error;
  const switching = !!st.switching;
  btnSend.disabled = !ready || switching;
  inputEl.disabled = !st.ready || switching;
  selMode.disabled = !ready || switching;
  selSandbox.disabled = !ready || switching;
  selApproval.disabled = !ready || switching;
  // 思考强度切换会热重载 LLM 插件，运行中禁用（避免打断当前回合）。
  selEffort.disabled = !ready || st.busy || switching;
  btnPlan.disabled = !ready || switching;
  btnNew.disabled = !ready || switching;

  if (st.sandbox) selSandbox.value = st.sandbox;
  if (st.approval) selApproval.value = st.approval;
  selEffort.value = st.reasoningEffort || "";
  btnPlan.classList.toggle("active", st.plan);
  planBadge.classList.toggle("hidden", !st.plan);
  busyBadge.classList.toggle("hidden", !st.busy);
  btnStop.classList.toggle("hidden", !st.busy);
}

// ===== 历史回放 =====

const COMPLETION_NOTICE_RE =
  /^(?:background job \S+ \([^\n]*?\) finished \[status: [^\]]+\]\. Read its output with job_output\.|cron job \S+ \([^\n]*?\) finished \[status: [^\]]+\]\. Read its output with cron_list\.)\s*/;

function stripCompletionNotices(text: string): string {
  let s = text.replace(/^\s+/, "");
  for (let i = 0; i < 8; i++) {
    const m = s.match(COMPLETION_NOTICE_RE);
    if (!m) break;
    s = s.slice(m[0].length).replace(/^\s+/, "");
  }
  return s;
}

async function loadHistory(): Promise<void> {
  const token = ++historyToken;
  let hist;
  try {
    hist = await Dsc.history();
  } catch {
    return;
  }
  if (token !== historyToken) return;
  clearBlocks();
  for (const m of hist.messages) renderHistoryMessage(m);
  pendingTools = pendingTools.filter((p) => !p.settled || true);
  pinnedToBottom = true;
  scrollToBottomIfPinned();
  updateHero();
}

function renderHistoryMessage(m: HistoryMessage): void {
  if (m.role === "user") {
    const text = stripCompletionNotices(m.content).trim();
    if (!text) return;
    const root = div("msg-user");
    const bubble = div("bubble");
    bubble.textContent = text;
    root.append(bubble);
    messages.append(root);
    return;
  }
  if (m.role === "assistant") {
    if (m.content.trim()) appendHistoryAssistant(m.content);
    return;
  }
  if (m.role === "tool") {
    if (m.kind === "tool_call") {
      lastToolArgs = m.toolArgs ?? "";
      const h = createToolCard(m.toolName ?? "tool", m.toolArgs ?? "");
      // 历史卡不自动滚到底（由 loadHistory 统一滚一次）
      pendingTools.push(h);
      lastHistoryCall = h;
      return;
    }
    const text = m.content ?? "";
    const isErr = !!m.isError || toolExitNonZero(text);
    let h = lastHistoryCall;
    if (!h || h.settled) h = createToolCard("tool", "");
    h.setResult(text, isErr);
    lastHistoryCall = null;
    return;
  }
}

// ===== 流式帧处理 =====

function finishStream(): void {
  closeStreamBlocks();
  for (const p of pendingTools) {
    if (!p.settled) p.settled = true;
  }
  pendingTools = [];
}

function handleFrame(f: Frame): void {
  if (f.wake && f.turn && f.turn !== lastWakeTurn) {
    lastWakeTurn = f.turn;
    appendSysInline("↻ 后台任务 / 定时任务通知唤醒");
  }
  if (f.turn) currentTurn = f.turn;
  if (f.step) currentStep = f.step;

  if (f.contextUsed) {
    usedTokens = f.contextUsed;
    renderMeter();
  }
  if (f.usage) {
    usagePrompt = f.usage.promptTokens;
    usageCacheRead = f.usage.cacheReadInputTokens;
    if (!f.contextUsed) {
      const used = f.usage.contextTokens || f.usage.promptTokens || f.usage.totalTokens;
      if (used > 0) {
        usedTokens = used;
        renderMeter();
      }
    }
  }
  if (f.decodeTps) decodeTps = f.decodeTps;
  if (f.startTps) startTps = f.startTps;
  renderMetrics();

  switch (f.status) {
    case "system": {
      const text = f.output ?? "";
      if (text) appendSystem(text, text.startsWith("错误"));
      break;
    }
    case "step_start": {
      closeStreamBlocks();
      break;
    }
    case "todo": {
      renderTodo(f.toolArgs ?? "");
      break;
    }
    case "reasoning": {
      appendReasoningDelta(f.reasoning ?? "");
      break;
    }
    case "streaming": {
      appendAssistantDelta(f.output ?? "");
      break;
    }
    case "tool": {
      handleToolFrame(f);
      break;
    }
    case "success": {
      finishStream();
      break;
    }
    case "error": {
      finishStream();
      const msg = (f.error ?? "").trim() || (f.output ?? "").trim() || "未知错误";
      appendSystem("错误: " + msg, true);
      break;
    }
  }
}

// ===== 提问（审批 / 计划评审 / 工具提问） =====

interface AskFormState {
  q: AskPrompt["questions"][number];
  selected: Set<string>;
  custom: string;
  customEl: HTMLTextAreaElement | null;
}

function openAskModal(p: AskPrompt): void {
  activeAsk = p;
  askStates = [];
  const body = el<HTMLElement>("ask-body");
  body.replaceChildren();
  el("ask-kind").textContent = p.kind === "approval" ? "审批" : p.kind === "plan-review" ? "计划评审" : "提问";
  el("ask-title").textContent =
    p.kind === "approval" ? "需要你的审批" : p.kind === "plan-review" ? "请评审计划" : "DSC 有问题要问你";

  p.questions.forEach((q, qi) => {
    const st: AskFormState = { q, selected: new Set<string>(), custom: "", customEl: null };
    askStates.push(st);
    const box = div("ask-q");
    if (q.header) box.append(divText("ask-header", q.header));
    box.append(divText("ask-question", q.question));
    if (q.detail) box.append(divText("ask-detail", q.detail));
    const opts = div("ask-opts");
    q.options.forEach((o) => {
      const label = document.createElement("label");
      label.className = "ask-opt";
      const inp = document.createElement("input");
      inp.type = q.multiSelect ? "checkbox" : "radio";
      inp.name = "ask-" + qi;
      inp.value = o.label;
      inp.addEventListener("change", () => {
        if (q.multiSelect) {
          if (inp.checked) st.selected.add(o.label);
          else st.selected.delete(o.label);
        } else {
          st.selected.clear();
          if (inp.checked) st.selected.add(o.label);
        }
        opts.querySelectorAll(".ask-opt").forEach((n) => n.classList.remove("selected"));
        opts.querySelectorAll<HTMLInputElement>("input").forEach((i) => {
          if (i.checked) i.closest(".ask-opt")?.classList.add("selected");
        });
      });
      const txt = div("opt-text");
      txt.append(divText("label", o.label));
      if (o.description) txt.append(divText("desc", o.description));
      label.append(inp, txt);
      opts.append(label);
    });
    if (q.options.length) box.append(opts);
    const ta = document.createElement("textarea");
    ta.className = "ask-custom";
    ta.placeholder = q.options.length ? "其他（自定义回答，可选）" : "输入你的回答";
    ta.addEventListener("input", () => {
      st.custom = ta.value;
    });
    st.customEl = ta;
    box.append(ta);
    body.append(box);
  });
  const err = divText("ask-error", "");
  err.id = "ask-error";
  body.append(err);

  el("ask-modal").classList.remove("hidden");
  const first = body.querySelector<HTMLInputElement | HTMLTextAreaElement>("input, textarea");
  first?.focus();
}

function closeAskModal(): void {
  activeAsk = null;
  askStates = [];
  el("ask-modal").classList.add("hidden");
  el<HTMLElement>("ask-body").replaceChildren();
}

async function submitAsk(): Promise<void> {
  const p = activeAsk;
  if (!p) return;
  const errEl = el<HTMLElement>("ask-error");
  errEl.textContent = "";
  const answers: AskAnswerItem[] = [];
  for (const st of askStates) {
    const selected = Array.from(st.selected);
    const custom = st.custom.trim();
    if (selected.length === 0 && !custom) {
      errEl.textContent = "请为每个问题选择一个选项，或填写自定义回答。";
      return;
    }
    answers.push({ id: st.q.id, selected, custom });
  }
  try {
    await Dsc.answer(p.id, { answers });
    closeAskModal();
  } catch (e) {
    errEl.textContent = "提交失败: " + errText(e);
  }
}

async function cancelAsk(): Promise<void> {
  const p = activeAsk;
  closeAskModal();
  if (!p) return;
  try {
    await Dsc.dismissAsk(p.id);
  } catch {
    /* 忽略：提问可能已被宿主撤销 */
  }
}

// ===== Toast =====

function pushToast(title: string, text = "", isErr = false): void {
  const t = div("toast" + (isErr ? " error" : ""));
  t.append(divText("t", title));
  if (text) t.append(divText("d", text));
  el("toasts").append(t);
  window.setTimeout(() => t.remove(), isErr ? 7000 : 5000);
}

// ===== 面板（技能 / 插件 / 定时 / 任务 / 配置 / 帮助） =====

function openPanel(title: string, build: (body: HTMLElement) => Promise<void> | void): void {
  el("panel-title").textContent = title;
  const body = el<HTMLElement>("panel-body");
  body.replaceChildren();
  el("panel-modal").classList.remove("hidden");
  panelOpen = true;
  Promise.resolve(build(body)).catch((e) => {
    body.append(divText("panel-error", "加载失败: " + errText(e)));
  });
}

function closePanel(): void {
  panelOpen = false;
  el("panel-modal").classList.add("hidden");
  el<HTMLElement>("panel-body").replaceChildren();
}

async function buildSkillsPanel(body: HTMLElement): Promise<void> {
  const sk = await Dsc.skills();
  if (!sk.total) {
    body.append(
      divText(
        "panel-empty",
        "尚未安装任何技能。可让模型调用 install_skill 安装，或将 SKILL.md 放入 ./skills/installed 目录。",
      ),
    );
    return;
  }
  for (const sec of sk.sections) {
    body.append(divText("ask-header", sec.title));
    for (const it of sec.items) {
      const row = div("panel-row");
      const main = div("main");
      main.append(divText("title", it.name), divText("sub", it.description));
      row.append(main);
      body.append(row);
    }
  }
}

function pluginTable(rows: PluginDto[], count: number): HTMLElement {
  const wrap = div("plugin-list");
  if (!rows.length) {
    wrap.append(divText("panel-empty", "（没有插件）"));
    return wrap;
  }
  const table = document.createElement("table");
  table.className = "plugin-table";
  const thead = document.createElement("thead");
  const hr = document.createElement("tr");
  for (const h of ["名称", "类型", "状态", "启用"]) {
    const th = document.createElement("th");
    th.textContent = h;
    hr.append(th);
  }
  thead.append(hr);
  const tbody = document.createElement("tbody");
  for (const p of rows) {
    const tr = document.createElement("tr");
    tr.append(
      divCell(p.name),
      divCell(p.type),
      divCell(p.state),
      divCell(p.enabled ? "yes" : "no", p.enabled ? "state-tag enabled" : "state-tag disabled"),
    );
    tbody.append(tr);
  }
  table.append(thead, tbody);
  wrap.append(table);
  if (count > 0) {
    wrap.append(divText("panel-empty", `共 ${count} 个（state: loaded=已加载; configured=配置未加载; orphan=磁盘未配置）`));
  }
  return wrap;
}

function divCell(text: string, cls = ""): HTMLTableCellElement {
  const td = document.createElement("td");
  if (cls) {
    const span = document.createElement("span");
    span.className = cls;
    span.textContent = text;
    td.append(span);
  } else {
    td.textContent = text;
  }
  return td;
}

async function buildPluginsPanel(body: HTMLElement): Promise<void> {
  const form = div("panel-form");
  const cmdInput = inputField("field grow", "list / install <name> <source> [--type tool] / remove <name> / upgrade / load / unload");
  const runBtn = button("执行", "small-btn");
  const refreshBtn = button("刷新列表", "small-btn");
  form.append(cmdInput, runBtn, refreshBtn);
  const status = divText("panel-note", "");
  const list = div("plugin-list");
  const out = divText("panel-pre", "");
  out.classList.add("hidden");
  const errEl = divText("panel-error", "");
  body.append(form, status, errEl, list, out);

  const run = async (sub: string, argv: string[]): Promise<void> => {
    status.textContent = "";
    errEl.textContent = "";
    out.classList.add("hidden");
    try {
      const res = await Dsc.pluginAdmin(sub, argv);
      if (res.plugins && res.plugins.length) {
        list.replaceChildren(pluginTable(res.plugins, res.count));
      } else if (res.text) {
        out.textContent = res.text;
        out.classList.remove("hidden");
      }
      if (res.note) status.textContent = res.note;
    } catch (e) {
      errEl.textContent = "错误: " + errText(e);
    }
  };
  runBtn.addEventListener("click", () => {
    const argv = splitArgs(cmdInput.value.trim());
    if (!argv.length) {
      void run("list", []);
      return;
    }
    const sub = argv[0] ?? "list";
    void run(sub, argv.slice(1));
  });
  refreshBtn.addEventListener("click", () => void run("list", []));
  cmdInput.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") {
      ev.preventDefault();
      runBtn.click();
    }
  });
  await run("list", []);
}

function cronRow(c: CronDto, refresh: () => Promise<void>, errEl: HTMLElement): HTMLElement {
  const row = div("panel-row cron-row");
  const main = div("main");
  const title = c.name ? `${c.name}（${c.id}）` : c.id;
  main.append(divText("title", title));
  const last = c.lastStatus
    ? `${c.lastStatus}${c.lastRunAt ? " @" + formatTime(c.lastRunAt) : ""}`
    : "-";
  main.append(
    divText(
      "sub",
      `cron=${c.cron} · ${c.enabled ? "启用" : "停用"} · 通知=${c.notify ? "on" : "off"} · 上次=${last}`,
    ),
  );
  main.append(divText("sub", "提示词：" + singleLine(c.prompt)));

  const actions = div("actions");
  const toggleBtn = button(c.enabled ? "停用" : "启用", "small-btn");
  toggleBtn.addEventListener("click", () => {
    void Dsc.cronSetEnabled(c.id, !c.enabled)
      .then(refresh)
      .catch((e) => (errEl.textContent = errText(e)));
  });
  const notifyBtn = button(c.notify ? "关闭通知" : "开启通知", "small-btn");
  notifyBtn.addEventListener("click", () => {
    void Dsc.cronSetNotify(c.id, !c.notify)
      .then(refresh)
      .catch((e) => (errEl.textContent = errText(e)));
  });
  const delBtn = button("删除", "small-btn danger");
  delBtn.addEventListener("click", () => {
    void Dsc.cronRemove(c.id)
      .then(refresh)
      .catch((e) => (errEl.textContent = errText(e)));
  });
  actions.append(toggleBtn, notifyBtn, delBtn);
  row.append(main, actions);
  return row;
}

async function buildCronsPanel(body: HTMLElement): Promise<void> {
  const errEl = divText("panel-error", "");
  const form = div("panel-form");
  const cronInput = inputField("field", "cron（5 段），如 0 8 * * *");
  cronInput.style.width = "190px";
  const promptInput = inputField("field grow", "任务提示词，如 写今日日报");
  const notifyLabel = document.createElement("label");
  notifyLabel.className = "pill";
  const notifyBox = document.createElement("input");
  notifyBox.type = "checkbox";
  notifyLabel.append(notifyBox, document.createTextNode("完成后通知模型"));
  const addBtn = button("添加任务", "small-btn");
  form.append(cronInput, promptInput, notifyLabel, addBtn);
  const note = divText("panel-note", "");
  const listEl = div("crons-list");

  const refresh = async (): Promise<void> => {
    errEl.textContent = "";
    listEl.replaceChildren();
    try {
      const items = await Dsc.cronList();
      if (!items.length) {
        listEl.append(divText("panel-empty", "（暂无定时任务，可在上方添加）"));
        return;
      }
      for (const c of items) listEl.append(cronRow(c, refresh, errEl));
    } catch (e) {
      errEl.textContent = "读取定时任务失败: " + errText(e);
    }
  };

  addBtn.addEventListener("click", () => {
    errEl.textContent = "";
    note.textContent = "";
    const expr = cronInput.value.trim();
    const prompt = promptInput.value.trim();
    if (!expr || !prompt) {
      errEl.textContent = "请填写 cron 表达式（5 段）与任务提示词。";
      return;
    }
    void Dsc.cronAdd(expr, prompt, notifyBox.checked)
      .then(async (c) => {
        cronInput.value = "";
        promptInput.value = "";
        notifyBox.checked = false;
        note.textContent = `已添加任务 ${c.id}`;
        await refresh();
      })
      .catch((e) => (errEl.textContent = "添加失败: " + errText(e)));
  });
  promptInput.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") {
      ev.preventDefault();
      addBtn.click();
    }
  });

  body.append(form, note, errEl, listEl);
  await refresh();
}

function jobRow(j: JobDto, detailEl: HTMLElement, refresh: () => Promise<void>, errEl: HTMLElement): HTMLElement {
  const row = div("panel-row");
  const main = div("main");
  const label = j.label ? `${j.id} — ${j.label}` : j.id;
  main.append(divText("title", label));
  const bits = [`[${j.kind}] ${j.status}`];
  if (j.detail) bits.push(j.detail);
  if (j.startedAt) bits.push("开始 " + formatTime(j.startedAt));
  if (j.finishedAt) bits.push("结束 " + formatTime(j.finishedAt));
  if (j.owner) bits.push("owner: " + j.owner);
  main.append(divText("sub", bits.join(" · ")));

  const actions = div("actions");
  const outBtn = button("查看输出", "small-btn");
  outBtn.addEventListener("click", () => {
    errEl.textContent = "";
    void Dsc.jobOutput(j.id)
      .then((rd) => {
        let text = `job ${j.id} [status: ${rd.snapshot.status}]`;
        if (rd.snapshot.detail) text += ` (${rd.snapshot.detail})`;
        if (rd.text) {
          text += "\n" + rd.text;
        } else if (rd.partial) {
          if (rd.partialBytes > rd.partial.length) {
            text += `\n(最近 ${rd.partial.length} 字节 / 共 ${rd.partialBytes} 字节；结束后给完整结果)`;
          } else {
            text += "\n(任务未结束，以下是目前的全部输出)";
          }
          text += "\n" + rd.partial;
        } else {
          text += "\n(no output yet)";
        }
        if (rd.snapshot.status === "running" || rd.snapshot.status === "stopping") {
          const dur = humanDuration(rd.snapshot.startedAt);
          if (dur) text += `\n已运行 ${dur}`;
          if (rd.lastActivity) text += `；上次活动 ${humanDuration(rd.lastActivity)} 前`;
        }
        detailEl.textContent = text;
        detailEl.classList.remove("hidden");
      })
      .catch((e) => (errEl.textContent = "读取失败: " + errText(e)));
  });
  actions.append(outBtn);
  if (j.status === "running" || j.status === "stopping") {
    const killBtn = button("取消", "small-btn danger");
    killBtn.addEventListener("click", () => {
      errEl.textContent = "";
      void Dsc.killJob(j.id, "")
        .then(async (res) => {
          errEl.textContent = res.message;
          await refresh();
        })
        .catch((e) => (errEl.textContent = "取消失败: " + errText(e)));
    });
    actions.append(killBtn);
  }
  row.append(main, actions);
  return row;
}

async function buildJobsPanel(body: HTMLElement): Promise<void> {
  const bar = div("panel-form");
  const refreshBtn = button("刷新", "small-btn");
  bar.append(refreshBtn);
  const errEl = divText("panel-error", "");
  const listEl = div("jobs-list");
  const detail = divText("panel-pre", "");
  detail.classList.add("hidden");

  const refresh = async (): Promise<void> => {
    errEl.textContent = "";
    listEl.replaceChildren();
    try {
      const items = await Dsc.jobs();
      if (!items.length) {
        listEl.append(divText("panel-empty", "(没有后台任务)"));
        return;
      }
      for (const j of items) listEl.append(jobRow(j, detail, refresh, errEl));
    } catch (e) {
      errEl.textContent = "读取后台任务失败: " + errText(e);
    }
  };
  refreshBtn.addEventListener("click", () => void refresh());
  body.append(bar, errEl, listEl, detail);
  await refresh();
}

async function buildConfigsPanel(body: HTMLElement): Promise<void> {
  const dto = await Dsc.configProfiles();
  if (!dto.profiles.length) {
    body.append(
      divText(
        "panel-empty",
        "未找到可切换的配置档。把另一份配置放在 config/ 下、命名为 config.<名称>.yaml 即可（config.example.yaml 这类模板会被忽略）。",
      ),
    );
    return;
  }
  const note = divText("panel-note", "");
  const errEl = divText("panel-error", "");
  body.append(divText("panel-empty", "切换的是整份 config.yaml（provider、插件表、窗口、会话目录等），需重启桌面版生效。"), note, errEl);
  for (const p of dto.profiles) {
    const row = div("panel-row");
    const main = div("main");
    main.append(divText("title", p.name + (p.active ? "（当前）" : "")));
    main.append(divText("sub", `${p.modified} · ${humanBytes(p.size)} · ${p.path}`));
    const actions = div("actions");
    if (p.active) {
      actions.append(divText("state-tag enabled", "当前"));
    } else {
      const sw = button("切换", "small-btn");
      sw.addEventListener("click", () => {
        errEl.textContent = "";
        sw.disabled = true;
        void Dsc.switchConfigProfile(p.name)
          .then((res) => {
            note.textContent = res.message ?? `配置已切换为 ${res.name}，请重启桌面版。`;
            pushToast("配置已切换", res.message ?? "请重启桌面版以加载新配置");
          })
          .catch((e) => {
            sw.disabled = false;
            errEl.textContent = "切换失败: " + errText(e);
          });
      });
      actions.append(sw);
    }
    row.append(main, actions);
    body.append(row);
  }
}

async function buildHelpPanel(body: HTMLElement): Promise<void> {
  const h = await Dsc.help();
  body.append(divText("panel-pre", h.text));
}

function projectRow(p: ProjectDto, refresh: () => Promise<void>, errEl: HTMLElement): HTMLElement {
  const row = div("panel-row project-row");
  const main = div("main");
  main.append(divText("title", p.name + (p.current ? "（当前）" : "") + (p.available ? "" : "（路径不存在）")));
  main.append(divText("sub", p.path));
  const actions = div("actions");
  if (p.available && !p.current) {
    const open = button("切换", "small-btn");
    open.addEventListener("click", () => {
      open.disabled = true;
      void Dsc.openProject(p.id)
        .then(() => refresh())
        .catch((e) => {
          open.disabled = false;
          errEl.textContent = "切换失败: " + errText(e);
        });
    });
    actions.append(open);
  }
  if (!p.available) {
    const locate = button("重新定位…", "small-btn");
    locate.addEventListener("click", () => {
      locate.disabled = true;
      void Dsc.relocateProject(p.id)
        .then(() => refresh())
        .catch((e) => {
          locate.disabled = false;
          errEl.textContent = "重新定位失败: " + errText(e);
        });
    });
    actions.append(locate);
  }
  const pin = button(p.pinned ? "取消置顶" : "置顶", "small-btn");
  pin.addEventListener("click", () => {
    void Dsc.setProjectPinned(p.id, !p.pinned)
      .then(() => refresh())
      .catch((e) => (errEl.textContent = "操作失败: " + errText(e)));
  });
  actions.append(pin);

  const rename = button("重命名", "small-btn");
  rename.addEventListener("click", () => {
    const name = window.prompt("项目名称", p.name);
    if (!name || !name.trim()) return;
    void Dsc.renameProject(p.id, name.trim())
      .then(() => refresh())
      .catch((e) => (errEl.textContent = "重命名失败: " + errText(e)));
  });
  actions.append(rename);

  const remove = button("移除", "small-btn danger");
  remove.addEventListener("click", () => {
    if (!window.confirm(`从列表移除项目「${p.name}」？（不会删除磁盘文件）`)) return;
    const deleteData = window.confirm("是否同时删除该项目的本地数据（会话/记忆/附件）？此操作不可恢复。\n选择「取消」= 只从列表移除。");
    void Dsc.removeProject(p.id, deleteData)
      .then(() => refresh())
      .catch((e) => (errEl.textContent = "移除失败: " + errText(e)));
  });
  actions.append(remove);

  row.append(main, actions);
  return row;
}

async function buildProjectsPanel(body: HTMLElement): Promise<void> {
  const errEl = divText("panel-error", "");
  const refresh = async (): Promise<void> => {
    body.replaceChildren(errEl);
    errEl.textContent = "";
    try {
      const list = await Dsc.projects();
      if (!list.length) {
        body.append(divText("panel-empty", "暂无项目。用「打开文件夹」把工作目录加入列表。"));
      }
      for (const p of list) {
        body.append(projectRow(p, refresh, errEl));
      }
      const actions = div("panel-actions");
      const open = button("打开文件夹…", "small-btn");
      open.addEventListener("click", () => {
        void pickAndOpenProject()
          .then(() => refresh())
          .catch((e) => (errEl.textContent = "打开项目失败: " + errText(e)));
      });
      actions.append(open);
      body.append(actions);
    } catch (e) {
      body.append(divText("panel-error", "加载项目失败: " + errText(e)));
    }
  };
  await refresh();
}

function openPanelByName(kind: string): void {
  switch (kind) {
    case "skills":
      openPanel("技能", buildSkillsPanel);
      break;
    case "plugins":
      openPanel("插件管理", buildPluginsPanel);
      break;
    case "crons":
      openPanel("定时任务", buildCronsPanel);
      break;
    case "jobs":
      openPanel("后台任务", buildJobsPanel);
      break;
    case "configs":
      openPanel("配置档", buildConfigsPanel);
      break;
    case "projects":
      openPanel("项目管理", buildProjectsPanel);
      break;
    case "help":
      openPanel("帮助", buildHelpPanel);
      break;
  }
}

// ===== 斜杆命令补全 =====

interface SuggestItem {
  cmd: string;
  insert: string;
  hint: string;
}

const BUILTIN_SUGGEST: SuggestItem[] = [
  { cmd: "/help", insert: "/help", hint: "显示帮助" },
  { cmd: "/clear", insert: "/clear", hint: "清空屏幕显示（不删会话记录）" },
  { cmd: "/skills", insert: "/skills", hint: "列出内置与外置技能" },
  { cmd: "/sessions", insert: "/sessions", hint: "列出会话" },
  { cmd: "/session", insert: "/session ", hint: "切换 / 新建 / 删除会话" },
  { cmd: "/mode", insert: "/mode ", hint: "切换工作模式（preset）" },
  { cmd: "/export", insert: "/export", hint: "导出当前会话为 Markdown" },
  { cmd: "/plan", insert: "/plan ", hint: "进入 / 退出 plan 模式（on|off）" },
  { cmd: "/config", insert: "/config ", hint: "查看或切换配置档" },
  { cmd: "/plugins", insert: "/plugins", hint: "插件列表（= /plugin list）" },
  { cmd: "/plugin", insert: "/plugin ", hint: "插件管理（list/install/remove/upgrade/load/unload）" },
  { cmd: "/crons", insert: "/crons", hint: "列出定时任务" },
  { cmd: "/cron", insert: "/cron ", hint: "定时任务管理（list/add/remove/on/off/notify）" },
  { cmd: "/jobs", insert: "/jobs", hint: "后台任务（list/output/kill）" },
  { cmd: "/sandbox", insert: "/sandbox ", hint: "沙箱策略（read-only|workspace|full-access）" },
  { cmd: "/approval", insert: "/approval ", hint: "审批策略（ask|never）" },
  { cmd: "/settings", insert: "/settings ", hint: "设置历史注入（history <N|off|unlimited>）" },
  { cmd: "/quit", insert: "/quit", hint: "退出应用" },
];

let suggestItems: SuggestItem[] = [];
let suggestIndex = 0;

function subsequence(haystack: string, needle: string): boolean {
  let i = 0;
  for (let j = 0; j < haystack.length && i < needle.length; j++) {
    if (haystack[j] === needle[i]) i++;
  }
  return i === needle.length;
}

function collectSuggest(): SuggestItem[] {
  const all = BUILTIN_SUGGEST.slice();
  const seen = new Set(all.map((s) => s.cmd));
  for (const c of host?.commands ?? []) {
    const cmd = "/" + c.name;
    if (seen.has(cmd)) continue;
    seen.add(cmd);
    all.push({ cmd, insert: cmd + " ", hint: c.summary || c.usage || "插件命令" });
  }
  return all;
}

function scrollSuggestActiveIntoView(): void {
  const active = suggestEl.querySelector<HTMLElement>(".suggest-item.active");
  if (!active) return;
  const box = suggestEl.getBoundingClientRect();
  const row = active.getBoundingClientRect();
  if (row.top < box.top) {
    suggestEl.scrollTop -= box.top - row.top + 2;
  } else if (row.bottom > box.bottom) {
    suggestEl.scrollTop += row.bottom - box.bottom + 2;
  }
}

function renderSuggest(): void {
  const prevScroll = suggestEl.scrollTop;
  suggestEl.replaceChildren();
  suggestItems.forEach((it, idx) => {
    const row = div("suggest-item" + (idx === suggestIndex ? " active" : ""));
    row.append(divText("cmd", it.cmd), divText("desc", it.hint));
    row.addEventListener("mousedown", (ev) => {
      ev.preventDefault();
      acceptSuggest(it);
    });
    suggestEl.append(row);
  });
  suggestEl.classList.remove("hidden");
  // 重建行会清空滚动位置：先还原，再把当前选中项滚进可见区（上下键翻页始终可见）。
  suggestEl.scrollTop = prevScroll;
  scrollSuggestActiveIntoView();
}

function hideSuggest(): void {
  suggestEl.classList.add("hidden");
  suggestEl.scrollTop = 0;
  suggestItems = [];
  suggestIndex = 0;
}

function updateSuggest(): void {
  const val = inputEl.value;
  if (!val.startsWith("/") || /\s/.test(val)) {
    hideSuggest();
    return;
  }
  const q = val.toLowerCase();
  const items = collectSuggest().filter((it) => {
    const s = it.cmd.toLowerCase();
    return s.startsWith(q) || subsequence(s, q);
  });
  if (!items.length) {
    hideSuggest();
    return;
  }
  suggestItems = items;
  if (suggestIndex >= items.length) suggestIndex = 0;
  renderSuggest();
}

function acceptSuggest(it: SuggestItem): void {
  inputEl.value = it.insert;
  autoGrow();
  hideSuggest();
  inputEl.focus();
  const len = inputEl.value.length;
  inputEl.setSelectionRange(len, len);
}

// ===== 发送 =====

function autoGrow(): void {
  inputEl.style.height = "auto";
  const h = Math.min(200, Math.max(42, inputEl.scrollHeight));
  inputEl.style.height = h + "px";
}

async function closeWindow(): Promise<void> {
  if (!isMyGo()) return;
  try {
    await currentWindow.close();
  } catch {
    /* 忽略 */
  }
}

async function submitInput(): Promise<void> {
  const raw = inputEl.value.trim();
  if (!raw) return;
  if (!host || !host.ready || host.error) {
    pushToast("宿主尚未就绪", host?.error || "请稍候再试。", true);
    return;
  }
  if (raw === "/clear") {
    inputEl.value = "";
    autoGrow();
    hideSuggest();
    clearBlocks();
    return;
  }
  if (raw === "/quit" || raw === "/exit") {
    inputEl.value = "";
    autoGrow();
    hideSuggest();
    await closeWindow();
    return;
  }
  const isSlash = raw.startsWith("/");
  inputEl.value = "";
  autoGrow();
  hideSuggest();

  let bubble: HTMLElement | null = null;
  if (!isSlash) {
    pinnedToBottom = true;
    bubble = appendUser(raw);
  }
  try {
    const res = await Dsc.send(raw);
    if (bubble) {
      if (res.warning) addUserTag(bubble, res.warning, "warn");
      if (res.images > 0) addUserTag(bubble, `图片 ×${res.images}`);
      if (res.injected) addUserTag(bubble, "已注入当前回合");
    }
  } catch (e) {
    if (bubble) addUserTag(bubble, "发送失败", "warn");
    appendSystem("错误: " + errText(e), true);
  }
}

// ===== 图片引用（@ 选择文件 / 外部拖入图片） =====

const IMAGE_EXT_RE = /\.(png|jpe?g|gif|webp)$/i;

function isImagePath(p: string): boolean {
  return IMAGE_EXT_RE.test(p);
}

// formatImageRef 把本地路径转成输入框里的 @ 引用；空格与制表符按宿主
// splitRefTokens 的转义约定写成 `\ ` / `\	`，避免带空格的路径被截断。
function formatImageRef(path: string): string {
  // 统一正斜杠（G:\... → G:/...），与宿主 normalizeBinaryPath / 界面显示一致；
  // 空格与制表符按宿主 splitRefTokens 的转义约定写成 `\ ` / `\	`。
  return "@" + path.replace(/\\/g, "/").replace(/ /g, "\\ ").replace(/\t/g, "\\\t");
}

function effortLabel(effort: string): string {
  switch (effort) {
    case "none":
      return "关闭";
    case "minimal":
      return "极低";
    case "low":
      return "低";
    case "medium":
      return "中";
    case "high":
      return "高";
    case "max":
      return "最高";
    default:
      return effort;
  }
}

function insertAtCaret(text: string): void {
  const start = inputEl.selectionStart ?? inputEl.value.length;
  const end = inputEl.selectionEnd ?? start;
  const before = inputEl.value.slice(0, start);
  inputEl.value = before + text + inputEl.value.slice(end);
  const pos = start + text.length;
  inputEl.setSelectionRange(pos, pos);
  autoGrow();
  updateSuggest();
}

function insertImageRefs(paths: string[]): void {
  const images = paths.filter(isImagePath);
  if (!images.length) {
    pushToast("仅支持图片文件", "支持 png / jpg / jpeg / gif / webp。", true);
    return;
  }
  inputEl.focus();
  for (const p of images) {
    const start = inputEl.selectionStart ?? inputEl.value.length;
    const before = inputEl.value.slice(0, start);
    const sep = before.length > 0 && !/\s$/.test(before) ? " " : "";
    insertAtCaret(sep + formatImageRef(p) + " ");
  }
  const skipped = paths.length - images.length;
  if (skipped > 0) {
    pushToast("已插入图片引用", `已忽略 ${skipped} 个非图片文件。`);
  }
  // 拖放结束后浏览器可能把焦点还给 body：下一拍再聚焦并恢复光标位置，
  // 这样用户拖完可以直接继续输入，不必再点一次输入框。
  const caret = inputEl.selectionStart ?? inputEl.value.length;
  setTimeout(() => {
    inputEl.focus();
    inputEl.setSelectionRange(caret, caret);
  }, 0);
}

let pickingImage = false;

async function pickImageRef(): Promise<void> {
  if (pickingImage) return;
  pickingImage = true;
  try {
    const path = await Dsc.pickImage();
    if (!path) {
      // 取消选择：保留用户按下的 @，可继续手动输入路径。
      insertAtCaret("@");
    } else if (isImagePath(path)) {
      insertImageRefs([path]);
    } else {
      pushToast("仅支持图片文件", "支持 png / jpg / jpeg / gif / webp。", true);
    }
  } catch (e) {
    insertAtCaret("@");
    pushToast("打开图片选择框失败", errText(e), true);
  } finally {
    pickingImage = false;
    inputEl.focus();
  }
}

// ===== UI 事件绑定 =====

function bindUi(): void {
  btnSend.addEventListener("click", () => void submitInput());

  btnTheme.addEventListener("click", () => {
    applyTheme(currentTheme() === "dark" ? "light" : "dark");
  });
  btnMenu.addEventListener("click", () => setSidebarOpen(true));
  btnSidebarClose.addEventListener("click", () => setSidebarOpen(false));
  backdrop.addEventListener("click", () => setSidebarOpen(false));

  btnStop.addEventListener("click", () => {
    void Dsc.interrupt().catch(() => {});
  });

  btnPlan.addEventListener("click", () => {
    if (!host) return;
    const on = !host.plan;
    void Dsc.setPlan(on).catch((e) => pushToast("切换 plan 模式失败", errText(e), true));
  });

  btnNew.addEventListener("click", () => {
    void Dsc.newSession()
      .then(() => pushToast("已新建会话"))
      .catch((e) => pushToast("新建会话失败", errText(e), true));
  });

  selMode.addEventListener("change", () => {
    const mode = selMode.value;
    void Dsc.setMode(mode).catch((e) => {
      pushToast("切换模式失败", errText(e), true);
      if (host?.mode) selMode.value = host.mode;
    });
  });

  selSandbox.addEventListener("change", () => {
    const policy = selSandbox.value;
    void Dsc.setSandbox(policy).catch((e) => {
      pushToast("切换沙箱策略失败", errText(e), true);
      if (host?.sandbox) selSandbox.value = host.sandbox;
    });
  });

  selApproval.addEventListener("change", () => {
    const policy = selApproval.value;
    void Dsc.setApproval(policy).catch((e) => {
      pushToast("切换审批策略失败", errText(e), true);
      if (host?.approval) selApproval.value = host.approval;
    });
  });

  selEffort.addEventListener("change", () => {
    const effort = selEffort.value;
    selEffort.disabled = true;
    void Dsc.setReasoningEffort(effort)
      .then(() => {
        pushToast(
          "思考强度已更新",
          effort ? `${effortLabel(effort)}（已写入 config.yaml 并即时生效）` : "已恢复默认（已写入 config.yaml 并即时生效）",
        );
      })
      .catch((e) => {
        pushToast("切换思考强度失败", errText(e), true);
        if (host) selEffort.value = host.reasoningEffort || "";
      })
      .finally(() => {
        if (host) selEffort.disabled = !(host.ready && !host.error) || host.busy;
      });
  });

  inputEl.addEventListener("input", () => {
    autoGrow();
    updateSuggest();
  });

  inputEl.addEventListener("keydown", (ev) => {
    const suggestOpen = !suggestEl.classList.contains("hidden");
    // 按 @ 弹出系统图片选择框（取消时回填 @，不影响手动输入 @ 路径）。
    if (ev.key === "@" && !ev.isComposing) {
      ev.preventDefault();
      if (!ev.repeat) void pickImageRef();
      return;
    }
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) {
      if (suggestOpen) {
        const picked = suggestItems[suggestIndex];
        if (picked) {
          ev.preventDefault();
          if (picked.cmd === inputEl.value.trim()) {
            hideSuggest();
            void submitInput();
          } else {
            acceptSuggest(picked);
          }
          return;
        }
      }
      ev.preventDefault();
      void submitInput();
      return;
    }
    if (suggestOpen && ev.key === "ArrowDown") {
      ev.preventDefault();
      suggestIndex = (suggestIndex + 1) % Math.max(1, suggestItems.length);
      renderSuggest();
      return;
    }
    if (suggestOpen && ev.key === "ArrowUp") {
      ev.preventDefault();
      suggestIndex = (suggestIndex - 1 + suggestItems.length) % Math.max(1, suggestItems.length);
      renderSuggest();
      return;
    }
    if (suggestOpen && ev.key === "Tab") {
      const picked = suggestItems[suggestIndex];
      if (picked) {
        ev.preventDefault();
        acceptSuggest(picked);
      }
      return;
    }
    if (ev.key === "Escape") {
      if (suggestOpen) {
        ev.preventDefault();
        ev.stopPropagation();
        hideSuggest();
      }
    }
  });

  for (const b of document.querySelectorAll<HTMLButtonElement>(".tool-btn")) {
    b.addEventListener("click", () => {
      const kind = b.dataset.panel;
      setSidebarOpen(false);
      if (kind) openPanelByName(kind);
    });
  }

  projectSwitch.addEventListener("click", (ev) => {
    ev.stopPropagation();
    projectMenu.classList.toggle("hidden");
  });
  document.addEventListener("click", (ev) => {
    if (projectMenu.classList.contains("hidden")) return;
    const target = ev.target as Node | null;
    if (target && (projectMenu.contains(target) || projectSwitch.contains(target))) return;
    projectMenu.classList.add("hidden");
  });

  el("panel-close").addEventListener("click", closePanel);
  el("panel-modal").addEventListener("mousedown", (ev) => {
    if (ev.target === el("panel-modal")) closePanel();
  });

  el("ask-submit").addEventListener("click", () => void submitAsk());
  el("ask-cancel").addEventListener("click", () => void cancelAsk());

  document.addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape") return;
    if (activeAsk) {
      ev.preventDefault();
      void cancelAsk();
      return;
    }
    if (panelOpen) {
      ev.preventDefault();
      closePanel();
      return;
    }
    if (!projectMenu.classList.contains("hidden")) {
      ev.preventDefault();
      projectMenu.classList.add("hidden");
      return;
    }
    if (!suggestEl.classList.contains("hidden")) {
      hideSuggest();
      return;
    }
    if (host?.busy) {
      void Dsc.interrupt().catch(() => {});
    }
  });

  // 估焦：点击会话主区空白处让输入框保持可写
  messages.addEventListener("click", () => {
    if (window.getSelection()?.toString()) return;
    inputEl.focus();
  });

  // 从资源管理器/访达等外部拖入图片文件：自动以 @路径 插入输入框。
  if (isMyGo()) {
    onFileDrop((drop) => {
      if (!drop.paths?.length) return;
      insertImageRefs(drop.paths);
    });
  }
}

// ===== 宿主事件订阅 =====

function subscribeHost(): void {
  events.dscState.on((st) => applyState(st));
  events.dscFrame.on((f) => handleFrame(f));
  events.dscAsk.on((p) => openAskModal(p));
  events.dscAskClosed.on((c) => {
    if (activeAsk && activeAsk.id === c.id) closeAskModal();
  });
  events.dscNotice.on((n) => {
    appendNotice(n);
    pushToast(n.title, n.text ?? "");
  });
}

// ===== 启动 =====

async function init(): Promise<void> {
  initTheme();
  bindUi();
  subscribeHost();
  autoGrow();
  updateStatus(null);
  updateHero();
  if (!isMyGo()) {
    bootError = "当前页面不在 MyGo 窗口中运行。请用 bun run dev 或打包后的桌面程序启动 DSC。";
    updateStatus(null);
    updateHero();
    return;
  }
  try {
    const st = await Dsc.state();
    applyState(st);
  } catch (e) {
    bootError = "调用宿主失败: " + errText(e);
    updateStatus(null);
    updateHero();
  }
}

void init();

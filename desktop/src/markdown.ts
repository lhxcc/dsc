// Markdown 与 LaTeX 公式渲染：移植自 seppia-kvmem WEB UI 的 md() / inlineMd() /
// extractMath() / highlight()（同一套设计语言与解析口径），公式用 KaTeX（npm 依赖，
// 字体随 Vite 打包进 dist，离线可用）。
//
// 安全：模型输出一律先 esc() 再拼装 HTML，不透传原始 HTML；链接限定 http(s)；
// KaTeX 默认 trust:false（不渲染 \href、\includegraphics 等），渲染失败退回原文。

import katex from "katex";

export function esc(s: string): string {
  return String(s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

// 大块代码不高亮：430 KB 的 JSON 会产出 2 MB 带 span 的 HTML，解析+排版代价远超收益，
// 而且用户真正想看的通常只是结构。
const MAX_HIGHLIGHT = 60000;

const KW = new Set(
  (
    "const let var function return if else for while do switch case break continue class struct enum " +
    "namespace template typename using typedef auto static inline constexpr consteval noexcept override " +
    "final virtual public private protected new delete try catch throw import export from default async " +
    "await yield def lambda pass with as in not and or is True False None true false null nullptr " +
    "undefined fn pub mut impl trait match loop mod crate ref move where type interface package go defer " +
    "chan select range map func int float double void bool char size_t int32_t int64_t uint32_t uint64_t " +
    "uint8_t float16 __global__ __device__ __shared__ __host__ cudaError_t cudaStream_t " +
    "SELECT FROM WHERE JOIN ORDER GROUP BY LIMIT INSERT UPDATE"
  ).split(" "),
);

export function highlight(raw: string, lang: string): string {
  const l = (lang || "").toLowerCase();
  const text = esc(raw);
  if (!l || /^(text|txt|plain)$/.test(l) || raw.length > MAX_HIGHLIGHT) return text;
  const hashCmt = /^(py|python|sh|bash|yaml|toml)$/.test(l);
  return text.replace(
    /(\/\/[^\n]*|#[^\n]*|\/\*[\s\S]*?\*\/|&quot;(?:\\.|[^&]|&(?!quot;))*?&quot;|'(?:\\.|[^'\n])*'|`(?:\\.|[^`])*`|\b\d+(?:\.\d+)?(?:[eE][+-]?\d+)?[uUlLfF]*\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g,
    (tok) => {
      if (tok.startsWith("//") || tok.startsWith("/*") || (hashCmt && tok.startsWith("#")))
        return `<span class="syn-cmt">${tok}</span>`;
      if (tok.startsWith("&quot;") || tok[0] === "'" || tok[0] === "`")
        return `<span class="syn-str">${tok}</span>`;
      if (/^\d/.test(tok)) return `<span class="syn-num">${tok}</span>`;
      if (KW.has(tok)) return `<span class="syn-kw">${tok}</span>`;
      return /^[A-Z][A-Za-z0-9_]+$/.test(tok) ? `<span class="syn-type">${tok}</span>` : tok;
    },
  );
}

export function inlineMd(text: string): string {
  return text
    .split(/(`[^`]+`)/g)
    .map((p) => {
      if (p.length >= 2 && p[0] === "`" && p.endsWith("`"))
        return `<code class="inline">${esc(p.slice(1, -1))}</code>`;
      // 链接正则限定长度，且没有 "](" 时整条跳过：JSON/压缩代码里的成片方括号曾让
      // 这条正则退化成 O(n²)（40 KB 花 244 ms），是长单行卡死的来源之一。
      let s = esc(p);
      if (s.includes("]("))
        s = s.replace(
          /\[([^\[\]\n]{1,400})\]\((https?:\/\/[^\s)\n]{1,2000})\)/g,
          '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>',
        );
      return s
        .replace(/\*\*([^*]+)\*\*|__([^_]+)__/g, (_, a: string, b: string) => `<strong>${a || b}</strong>`)
        .replace(/~~([^~]+)~~/g, "<del>$1</del>")
        .replace(/(^|[^*])\*([^*\n]+)\*/g, "$1<em>$2</em>");
    })
    .join("");
}

// KaTeX 渲染一段公式。认 $$…$$、\[…\]（显示）和 \(…\)、$…$（行内）。单美元会与价格撞车，
// 所以按 Pandoc 的 tex_math_dollars 加守卫：开 $ 后不能是空白、收 $ 前不能是空白、收 $ 后
// 不能紧跟数字、不跨行、\$ 转义不认——「$5」「$5 与 $10」都不会被当成公式。渲染失败退回
// 原文并转义，一段写坏的公式不该把整条消息吃掉。
function renderMath(tex: string, display: boolean, raw?: string): string {
  const body = String(tex).trim();
  const fallback = esc(raw !== undefined ? raw : display ? "$$" + body + "$$" : "\\(" + body + "\\)");
  if (!body) return "";
  try {
    return (
      '<span class="md-math' +
      (display ? " md-math-d" : "") +
      '">' +
      katex.renderToString(body, { displayMode: display, throwOnError: false, strict: "ignore" }) +
      "</span>"
    );
  } catch {
    return fallback;
  }
}

// 上游渲染只做行内标记，$$…$$ 会原样落进 <p>。这里按占位符先把公式抽出来交给 KaTeX，再让
// 原渲染器处理剩下的文本，最后换回 KaTeX 的 HTML——这样 esc()、粗斜体、行内 code 的正则
// 都碰不到公式本体。反引号（行内 code 与围栏）整体跳过，代码里的 $$、\( 与 $ 不渲染。
const MATH_RE = /\$\$([\s\S]+?)\$\$|\\\[([\s\S]+?)\\\]|\\\(([\s\S]+?)\\\)/y;
// 单美元行内公式：内容不跨行、首尾不带空白（开 $ 后紧跟的不是空白或 $，收 $ 前不是空白或 \），
// 开 $ 前不是 $ 或 \（避免吃到 $$ 与 \$），收 $ 后不跟数字或 $（否则 "$5-$10" 会变成 5-）。
const DOLLAR_RE = /(?<![\\$])\$(?![\s$])((?:\\.|[^\\$\n])+?)(?<![\\\s])\$(?![\d$])/y;

function extractMath(text: string, math: string[]): string {
  let out = "";
  let i = 0;
  while (i < text.length) {
    if (text[i] === "`") {
      let n = 1;
      while (text[i + n] === "`") n++;
      const close = "`".repeat(n);
      const j = text.indexOf(close, i + n);
      const end = j < 0 ? text.length : j + n;
      out += text.slice(i, end);
      i = end;
      continue;
    }
    MATH_RE.lastIndex = i;
    // 一个配错对的 \( 会把后面的围栏和正文整片吞进来，所以跨过反引号的候选一律不认。
    const m = MATH_RE.exec(text);
    const hit =
      m && !m[0].includes("`")
        ? {
            tex: m[1] ?? m[2] ?? m[3] ?? "",
            display: m[1] !== undefined || m[2] !== undefined,
            len: m[0].length,
            raw: m[0],
          }
        : null;
    let found = hit;
    if (!found) {
      DOLLAR_RE.lastIndex = i;
      const d = DOLLAR_RE.exec(text);
      if (d && !d[0].includes("`"))
        found = { tex: d[1] ?? "", display: false, len: d[0].length, raw: d[0] };
    }
    if (found) {
      math.push(renderMath(found.tex, found.display, found.raw));
      out += "\uE000" + (math.length - 1) + "\uE001";
      i += found.len;
      continue;
    }
    out += text[i++] ?? "";
  }
  return out;
}

function codeBlockHTML(langRaw: string, body: string): string {
  const lang = langRaw.trim().split(/\s+/)[0] || "text";
  const bodyHTML = highlight(body, lang);
  // 围栏语言名未做高亮前的转义；只提供「复制」——不执行模型写的 HTML/脚本，
  // 桌面窗口里没有第二个沙箱域，不能像 WEB UI 那样开预览/运行 iframe。
  const acts = `<button class="copy-sm code-copy" type="button" title="复制代码"><span>复制</span></button>`;
  return (
    `<div class="code-wrap"><div class="code-bar"><span>${esc(lang)}</span>` +
    `<div class="code-acts">${acts}</div></div>` +
    `<pre><code>${bodyHTML}</code></pre></div>`
  );
}

export function renderMarkdownHTML(src: string): string {
  const math: string[] = [];
  const lines = extractMath(String(src || "").replace(/\r\n/g, "\n"), math).split("\n");
  const isBlock = (l: string): boolean =>
    !l.trim() ||
    /^(?:```|#{1,4}\s+|>\s?|\s*[-*+]\s+|\s*\d+\.\s+|\s*([-*_])\1\1+\s*$)/.test(l);
  const cells = (r: string): string[] =>
    r.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
  let out = "";
  let i = 0;
  let guard = 0;
  while (i < lines.length) {
    // 每一轮都必须至少吃掉一行。任何分支忘了推进 i 都会变成死循环，而那意味着整个
    // 标签页永久无响应——这里宁可少渲染几行，也不允许挂死。
    if (++guard > lines.length + 16) break;
    const line = lines[i] ?? "";
    const fence = line.match(/^(`{3,})([^`]*)$/);
    if (fence && fence[1]) {
      const close = new RegExp("^`{" + fence[1].length + ",}\\s*$");
      const lang = (fence[2] ?? "").trim();
      const buf: string[] = [];
      for (i++; i < lines.length && !close.test(lines[i] ?? ""); i++) buf.push(lines[i] ?? "");
      if (i < lines.length) i++;
      out += codeBlockHTML(lang, buf.join("\n"));
    } else if (/^\s*([-*_])\1\1+\s*$/.test(line)) {
      out += "<hr>";
      i++;
    } else if (/^(#{1,4})\s+(.*)$/.test(line)) {
      const hm = line.match(/^(#{1,4})\s+(.*)$/);
      const hs = hm?.[1] ?? "#";
      const body = hm?.[2] ?? "";
      out += `<h${hs.length}>${inlineMd(body)}</h${hs.length}>`;
      i++;
    } else if (/^>\s?/.test(line)) {
      const q: string[] = [];
      while (i < lines.length && /^>\s?/.test(lines[i] ?? "")) q.push((lines[i++] ?? "").replace(/^>\s?/, ""));
      out += `<blockquote>${inlineMd(q.join("\n")).replace(/\n/g, "<br>")}</blockquote>`;
    } else if (
      i + 1 < lines.length &&
      /\|/.test(line) &&
      /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1] ?? "")
    ) {
      const ths = cells(line)
        .map((c) => `<th>${inlineMd(c)}</th>`)
        .join("");
      i += 2;
      let rows = "";
      while (i < lines.length && /\|/.test(lines[i] ?? "") && (lines[i] ?? "").trim())
        rows +=
          "<tr>" +
          cells(lines[i++] ?? "")
            .map((c) => `<td>${inlineMd(c)}</td>`)
            .join("") +
          "</tr>";
      out += `<div class="table-wrap"><table><thead><tr>${ths}</tr></thead><tbody>${rows}</tbody></table></div>`;
    } else if (/^\s*([-*+]|\d+\.)\s+/.test(line)) {
      const ord = /^\s*\d+\.\s+/.test(line);
      const re = ord ? /^\s*\d+\.\s+/ : /^\s*[-*+]\s+/;
      let items = "";
      while (i < lines.length && re.test(lines[i] ?? ""))
        items += `<li>${inlineMd((lines[i++] ?? "").replace(re, ""))}</li>`;
      out += ord ? `<ol>${items}</ol>` : `<ul>${items}</ul>`;
    } else if (/^\uE000\d+\uE001$/.test(line.trim())) {
      // 独占一行的公式不加 <p>：块级公式自带间距，再套一层段落会多出一段空白。
      out += math[Number(line.trim().slice(1, -1))] ?? "";
      i++;
    } else if (!line.trim()) {
      i++;
    } else {
      const para: string[] = [];
      while (i < lines.length && !isBlock(lines[i] ?? "")) para.push(lines[i++] ?? "");
      if (!para.length) para.push(lines[i++] ?? "");
      out += `<p>${inlineMd(para.join("\n")).replace(/\n/g, "<br>")}</p>`;
    }
  }
  // 占位符换回 KaTeX 的 HTML。行内公式可能落在 <code> 之外任何位置，统一在这里替换。
  return out.replace(/\uE000(\d+)\uE001/g, (_, n: string) => math[Number(n)] ?? "");
}

// ===== 流式增量渲染 =====
//
// 与 seppia 相同：正文在流式期间按动画帧合并渲染，围栏外文本提交到最后一个空行后不再重解析，
// 未闭合的围栏流式 appendData 到单个 <pre>；收尾（finish）时用 renderMarkdownHTML 整体重排，
// 补上语言标签、高亮与闭合围栏后的正文。跨空行的 $$…$$ / \[…\] 在闭合前不提交。
export class LiveMarkdown {
  private raw = "";
  private committed = 0;
  private scanPos = 0;
  private fenceOpen = false;
  private mathOpen = false;
  private fenceOpenStart = -1;
  private fenceBodyStart = -1;
  private fenceCloseStart = -1;
  private fenceEl: { wrap: HTMLElement; text: Text } | null = null;
  private tail: HTMLElement | null = null;
  private rafId = 0;
  private dirty = false;
  private finished = false;

  constructor(
    private readonly host: HTMLElement,
    private readonly afterPaint?: () => void,
  ) {}

  text(): string {
    return this.raw;
  }

  append(delta: string): void {
    if (this.finished || !delta) return;
    this.raw += delta;
    this.dirty = true;
    if (!this.rafId) this.rafId = requestAnimationFrame(() => this.paint());
  }

  finish(): void {
    if (this.finished) return;
    this.finished = true;
    if (this.rafId) {
      cancelAnimationFrame(this.rafId);
      this.rafId = 0;
    }
    this.dirty = false;
    this.host.innerHTML = this.raw ? renderMarkdownHTML(this.raw) : "";
    this.afterPaint?.();
  }

  // 丢弃（清空会话时用），不再触发任何渲染。
  cancel(): void {
    this.finished = true;
    if (this.rafId) cancelAnimationFrame(this.rafId);
    this.rafId = 0;
  }

  private tailEl(): HTMLElement {
    if (!this.tail) {
      const d = document.createElement("div");
      d.className = "md-tail";
      this.tail = d;
    }
    return this.tail;
  }

  private advanceStable(): number | null {
    const src = this.raw;
    let i = this.scanPos;
    let stable: number | null = null;
    while (i < src.length) {
      const nl = src.indexOf("\n", i);
      if (nl === -1) break;
      const line = src.slice(i, nl);
      if (/^```/.test(line)) {
        this.fenceOpen = !this.fenceOpen;
        if (this.fenceOpen) {
          this.fenceOpenStart = i;
          this.fenceBodyStart = nl + 1;
          this.fenceCloseStart = -1;
        } else {
          this.fenceCloseStart = i;
          stable = nl + 1;
        }
      } else if (!this.fenceOpen) {
        // 奇数个 $$ 说明这一行把公式开了或关了；\[ 与 \] 同理。
        if ((line.match(/\$\$/g) ?? []).length % 2 === 1) this.mathOpen = !this.mathOpen;
        if (/\\\[/.test(line)) this.mathOpen = true;
        if (/\\\]/.test(line)) this.mathOpen = false;
        if (!this.mathOpen && !line.trim()) stable = nl + 1;
      }
      i = nl + 1;
    }
    this.scanPos = i;
    return stable;
  }

  // 围栏内的正文不走 md()：那会把「还没闭合的代码」当成普通段落吐到框外，而且每帧重解析
  // 整段代码是 O(n²)。这里给每个围栏建一个真正的 <pre>，只 appendData 增量。
  private makeFence(): { wrap: HTMLElement; text: Text } {
    const wrap = document.createElement("div");
    wrap.className = "code-wrap";
    const pre = document.createElement("pre");
    const code = document.createElement("code");
    const text = document.createTextNode("");
    code.append(text);
    pre.append(code);
    wrap.append(pre);
    this.host.insertBefore(wrap, this.tailEl());
    return { wrap, text };
  }

  private appendChunk(html: string): void {
    const t = this.tailEl();
    const tmp = document.createElement("div");
    tmp.innerHTML = html;
    while (tmp.firstChild) this.host.insertBefore(tmp.firstChild, t);
  }

  private paint(): void {
    this.rafId = 0;
    if (!this.dirty || this.finished) return;
    this.dirty = false;
    // 一行到底的内容（JSON、压缩过的代码）永远等不到空行，尾巴会无界增长；每帧重渲染整段
    // 尾巴就是 O(n²)。尾巴超过 TAIL_COMMIT 就把前面整段提交掉，只留 TAIL_KEEP 继续增量渲染。
    const TAIL_COMMIT = 3000;
    const TAIL_KEEP = 400;
    const t = this.tailEl();
    if (t.parentNode !== this.host) this.host.append(t);
    const stable = this.advanceStable();
    if (this.fenceOpen) {
      if (this.committed < this.fenceOpenStart) {
        this.appendChunk(renderMarkdownHTML(this.raw.slice(this.committed, this.fenceOpenStart)));
        this.committed = this.fenceOpenStart;
      }
      if (this.committed < this.fenceBodyStart) this.committed = this.fenceBodyStart;
      if (!this.fenceEl) this.fenceEl = this.makeFence();
      if (this.raw.length > this.committed) {
        this.fenceEl.text.appendData(this.raw.slice(this.committed));
        this.committed = this.raw.length;
      }
      t.innerHTML = "";
    } else {
      if (this.fenceEl) {
        // 刚闭合：把这段期间误追加进去的结束标记（及同一帧里跟在它后面的文字）剪掉，
        // 正文留在 <pre> 里。提交点只推进到结束标记那一行的行末——不能用 stable，
        // 它可能已经越过结束标记后面的空行，把紧跟围栏的正文一起跳过去。
        this.fenceEl.text.data = this.raw.slice(
          this.fenceBodyStart,
          this.fenceCloseStart >= 0 ? this.fenceCloseStart : this.raw.length,
        );
        const closeEnd =
          this.fenceCloseStart >= 0 ? this.raw.indexOf("\n", this.fenceCloseStart) + 1 : 0;
        this.fenceEl = null;
        this.fenceOpenStart = -1;
        this.fenceBodyStart = -1;
        this.fenceCloseStart = -1;
        if (closeEnd > 0) this.committed = closeEnd;
        else if (stable != null) this.committed = Math.min(this.committed, stable);
      }
      if (stable != null && stable > this.committed) {
        this.appendChunk(renderMarkdownHTML(this.raw.slice(this.committed, stable)));
        this.committed = stable;
      }
      if (this.raw.length - this.committed > TAIL_COMMIT) {
        const cut = this.raw.length - this.committed - TAIL_KEEP;
        this.appendChunk(renderMarkdownHTML(this.raw.slice(this.committed, this.committed + cut)));
        this.committed += cut;
        this.scanPos = Math.max(this.scanPos, this.committed);
      }
      t.innerHTML = renderMarkdownHTML(this.raw.slice(this.committed));
    }
    this.afterPaint?.();
  }
}

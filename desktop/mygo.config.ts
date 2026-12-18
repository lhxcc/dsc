import { defineConfig } from "mygo-cli";

// DSC 桌面版：mygo 承载窗口与绑定，Go 侧直接复用仓库根模块的 core / boot 等包，
// 前端只做 TUI 的桌面化呈现。
export default defineConfig({
  name: "DSC-Desktop",
  slug: "dsc-desktop",
  identifier: "com.dsc.desktop",
  version: "3.1.1",
  main: ".",
  devUrl: "http://localhost:5173",
  devCommand: "bun run dev:web",
  buildCommand: "bun run build:web",
  frontendDist: "dist",
  bindings: "src/mygo.ts",
  out: "build",
});

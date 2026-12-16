// 构建桌面版的内置 DSC 运行时。
//
// 流程：
//   1. 调用仓库根目录的 builder（builder.exe / go build 产物）生成
//      dist/dsc-for-<platform>/（含 dsc.exe、plugins/、config/、skills/ 等完整发布目录）；
//   2. 把整份发布目录镜像到 desktop/resources/<platform>/dsc-runtime/；
//   3. 随后 mygo build 会把它作为 resources 一并复制到桌面版构建目录
//      （build/<platform>/dsc-runtime/），并打进安装包。
//
// 桌面版启动时优先使用这份内置运行时，不再依赖外部 DSC_HOME 或运行目录。
//
// 用法：
//   node scripts/prepare-runtime.mjs            # 总是重新构建并同步运行时
//   node scripts/prepare-runtime.mjs --if-missing  # 仅在 resources/<platform>/dsc-runtime 缺失时构建（dev 用）

import { spawnSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, rmSync, statSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const desktopDir = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repoRoot = resolve(desktopDir, "..");
const flags = new Set(process.argv.slice(2));
const ifMissing = flags.has("--if-missing");
const builderDir = join(repoRoot, "builder");

const PLATFORMS = {
  "win32-x64": { name: "windows-amd64", exe: "dsc.exe" },
  "win32-arm64": { name: "windows-arm64", exe: "dsc.exe" },
  "linux-x64": { name: "linux-amd64", exe: "dsc" },
  "linux-arm64": { name: "linux-arm64", exe: "dsc" },
  "darwin-x64": { name: "darwin-amd64", exe: "dsc" },
  "darwin-arm64": { name: "darwin-arm64", exe: "dsc" },
};

const platform = PLATFORMS[`${process.platform}-${process.arch}`];
if (!platform) {
  console.error(`[runtime] 不支持的平台: ${process.platform}/${process.arch}`);
  process.exit(1);
}

const exeName = process.platform === "win32" ? "builder.exe" : "builder";
const builderBin = join(builderDir, exeName);
const releaseDir = join(repoRoot, "dist", `dsc-for-${platform.name}`);
const runtimeDir = join(desktopDir, "resources", platform.name, "dsc-runtime");

function log(msg) {
  console.log(`[runtime] ${msg}`);
}

function newestMtime(paths) {
  let newest = 0;
  for (const p of paths) {
    try {
      newest = Math.max(newest, statSync(p).mtimeMs);
    } catch {
      /* 忽略缺失文件 */
    }
  }
  return newest;
}

function ensureBuilder() {
  const sources = [join(builderDir, "builder.go"), join(builderDir, "go.mod")];
  const binTime = existsSync(builderBin) ? statSync(builderBin).mtimeMs : 0;
  if (binTime > newestMtime(sources)) return;
  log("编译 builder ...");
  const r = spawnSync("go", ["build", "-o", exeName, "."], {
    cwd: builderDir,
    stdio: "inherit",
  });
  if (r.status !== 0) {
    console.error("[runtime] builder 编译失败");
    process.exit(1);
  }
}

function runBuilder() {
  ensureBuilder();
  log(`调用 builder 生成 dist/dsc-for-${platform.name} ...`);
  const r = spawnSync(builderBin, [], { cwd: builderDir, stdio: "inherit" });
  if (r.status !== 0) {
    console.error(`[runtime] builder 执行失败（退出码 ${r.status}）`);
    process.exit(1);
  }
  if (!existsSync(join(releaseDir, platform.exe))) {
    console.error(`[runtime] builder 未产出 ${join(releaseDir, platform.exe)}`);
    process.exit(1);
  }
}

function mirrorDir(src, dst) {
  mkdirSync(dirname(dst), { recursive: true });
  if (process.platform === "win32") {
    // robocopy /MIR 镜像目录；退出码 0-7 表示成功，>=8 才是失败。
    const r = spawnSync(
      "robocopy",
      [src, dst, "/MIR", "/NFL", "/NDL", "/NJH", "/NJS", "/NP", "/MT:8"],
      { stdio: "inherit" },
    );
    if (r.status === null || r.status >= 8) {
      console.error(`[runtime] 复制运行时失败（robocopy 退出码 ${r.status}）`);
      process.exit(1);
    }
    return;
  }
  rmSync(dst, { recursive: true, force: true });
  cpSync(src, dst, { recursive: true });
}

if (ifMissing && existsSync(join(runtimeDir, platform.exe))) {
  log(`已存在 resources/${platform.name}/dsc-runtime，跳过构建`);
  process.exit(0);
}

runBuilder();
log(`同步运行时 → resources/${platform.name}/dsc-runtime ...`);
mirrorDir(releaseDir, runtimeDir);
if (!existsSync(join(runtimeDir, platform.exe))) {
  console.error(`[runtime] 同步后仍缺少 ${platform.exe}`);
  process.exit(1);
}
log("完成：mygo build 会把 dsc-runtime/ 随桌面版一起分发");

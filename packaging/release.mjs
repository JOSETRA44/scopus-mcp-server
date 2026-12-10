#!/usr/bin/env node
// Builds the Claude Desktop extension (.mcpb) and the npm packages from a
// GoReleaser dist/ folder.
//
//   node packaging/release.mjs mcpb <version> [dist] [out]
//   node packaging/release.mjs npm  <version> [dist] [out]
//
// Binaries are located through dist/artifacts.json, so GoReleaser's folder
// naming does not matter.
import { execFileSync } from "node:child_process";
import { chmodSync, copyFileSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const [mode, rawVersion, distArg = "dist", outArg = "dist/packages"] = process.argv.slice(2);
if (!["mcpb", "npm"].includes(mode) || !rawVersion) {
  console.error("usage: node packaging/release.mjs <mcpb|npm> <version> [dist] [out]");
  process.exit(2);
}
const version = rawVersion.replace(/^v/, "");
if (!/^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/.test(version)) {
  console.error(`invalid version ${rawVersion}`);
  process.exit(2);
}
const dist = path.resolve(root, distArg);
const out = path.resolve(root, outArg);
mkdirSync(out, { recursive: true });

const artifacts = JSON.parse(readFileSync(path.join(dist, "artifacts.json"), "utf8"));
function binary(goos, goarch) {
  const isBinary = (x) => /scopus-mcp(\.exe)?$/.test(x.path) && x.goos === goos;
  const a =
    goarch === "all"
      ? artifacts.find((x) => isBinary(x) && (/universal/i.test(x.type) || x.goarch === "all"))
      : artifacts.find((x) => isBinary(x) && x.type === "Binary" && x.goarch === goarch);
  if (!a) {
    const seen = artifacts.filter((x) => x.goos === goos).map((x) => `${x.type} ${x.goos}/${x.goarch} ${x.path}`);
    throw new Error(`no ${goos}/${goarch} binary in artifacts.json; found:\n  ${seen.join("\n  ")}`);
  }
  return path.resolve(root, a.path);
}

function copyExecutable(from, to) {
  mkdirSync(path.dirname(to), { recursive: true });
  copyFileSync(from, to);
  chmodSync(to, 0o755);
}

const repo = "https://github.com/JOSETRA44/scopus-mcp-server";

if (mode === "mcpb") {
  // One bundle for Claude Desktop on macOS (universal) and Windows (x64,
  // which also runs on Windows on ARM through emulation).
  const stage = path.join(out, "mcpb-stage");
  rmSync(stage, { recursive: true, force: true });
  const manifest = JSON.parse(readFileSync(path.join(root, "packaging/mcpb/manifest.json"), "utf8"));
  manifest.version = version;
  mkdirSync(stage, { recursive: true });
  writeFileSync(path.join(stage, "manifest.json"), JSON.stringify(manifest, null, 2) + "\n");
  copyExecutable(binary("darwin", "all"), path.join(stage, "server/scopus-mcp"));
  copyExecutable(binary("windows", "amd64"), path.join(stage, "server/scopus-mcp.exe"));
  copyFileSync(path.join(root, "LICENSE"), path.join(stage, "LICENSE"));
  const target = path.join(out, "scopus-mcp.mcpb");
  const mcpb = process.env.MCPB_BIN || "mcpb";
  execFileSync(mcpb, ["validate", path.join(stage, "manifest.json")], { stdio: "inherit" });
  execFileSync(mcpb, ["pack", stage, target], { stdio: "inherit" });
  rmSync(stage, { recursive: true, force: true });
  console.log(`wrote ${target}`);
}

if (mode === "npm") {
  const platforms = [
    ["darwin", "arm64", "darwin", "arm64"],
    ["darwin", "x64", "darwin", "amd64"],
    ["linux", "x64", "linux", "amd64"],
    ["linux", "arm64", "linux", "arm64"],
    ["win32", "x64", "windows", "amd64"],
    ["win32", "arm64", "windows", "arm64"],
  ];
  const common = {
    version,
    license: "MIT",
    repository: { type: "git", url: `git+${repo}.git` },
    homepage: repo,
    bugs: `${repo}/issues`,
  };
  const optional = {};
  const written = [];
  for (const [os, cpu, goos, goarch] of platforms) {
    const name = `scopus-mcp-server-${os}-${cpu}`;
    const dir = path.join(out, "npm", name);
    rmSync(dir, { recursive: true, force: true });
    const exe = os === "win32" ? "scopus-mcp.exe" : "scopus-mcp";
    copyExecutable(binary(goos, goarch), path.join(dir, "bin", exe));
    writeFileSync(
      path.join(dir, "package.json"),
      JSON.stringify({ name, ...common, description: `scopus-mcp binary for ${os}-${cpu}`, os: [os], cpu: [cpu], files: ["bin/"] }, null, 2) + "\n"
    );
    writeFileSync(path.join(dir, "README.md"), `Platform binary for [scopus-mcp-server](${repo}). Install \`scopus-mcp-server\` instead.\n`);
    optional[name] = version;
    written.push(dir);
  }
  const mainDir = path.join(out, "npm", "scopus-mcp-server");
  rmSync(mainDir, { recursive: true, force: true });
  mkdirSync(path.join(mainDir, "bin"), { recursive: true });
  copyFileSync(path.join(root, "packaging/npm/scopus-mcp.js"), path.join(mainDir, "bin/scopus-mcp.js"));
  chmodSync(path.join(mainDir, "bin/scopus-mcp.js"), 0o755);
  copyFileSync(path.join(root, "README.md"), path.join(mainDir, "README.md"));
  copyFileSync(path.join(root, "LICENSE"), path.join(mainDir, "LICENSE"));
  writeFileSync(
    path.join(mainDir, "package.json"),
    JSON.stringify(
      {
        name: "scopus-mcp-server",
        ...common,
        description: "Scopus MCP server: search Elsevier Scopus from Claude, ChatGPT, Cursor and other MCP clients with your own API key.",
        keywords: ["mcp", "model-context-protocol", "scopus", "elsevier", "research", "claude", "cursor"],
        mcpName: "io.github.JOSETRA44/scopus-mcp-server",
        bin: { "scopus-mcp": "bin/scopus-mcp.js", "scopus-mcp-server": "bin/scopus-mcp.js" },
        files: ["bin/", "README.md", "LICENSE"],
        engines: { node: ">=18" },
        optionalDependencies: optional,
      },
      null,
      2
    ) + "\n"
  );
  written.push(mainDir);
  // Platform packages first: the main package depends on them.
  writeFileSync(path.join(out, "npm", "publish-order.txt"), written.join("\n") + "\n");
  console.log(`wrote ${written.length} npm packages under ${path.join(out, "npm")}`);
}

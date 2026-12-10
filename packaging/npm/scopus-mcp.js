#!/usr/bin/env node
// Launcher for the scopus-mcp Go binary installed through npm/npx.
// The binary for this platform comes from an optional dependency
// (scopus-mcp-server-<os>-<cpu>); npm installs only the matching one.
"use strict";

const { spawnSync } = require("node:child_process");
const path = require("node:path");

const pkg = `scopus-mcp-server-${process.platform}-${process.arch}`;
const exe = process.platform === "win32" ? "scopus-mcp.exe" : "scopus-mcp";

let binary;
try {
  binary = path.join(path.dirname(require.resolve(`${pkg}/package.json`)), "bin", exe);
} catch {
  console.error(
    `scopus-mcp: no prebuilt binary for ${process.platform}/${process.arch} (package ${pkg}).\n` +
      "Install it from https://github.com/JOSETRA44/scopus-mcp-server/releases instead."
  );
  process.exit(1);
}

// Tell the binary it was started through npx, so `scopus-mcp install`
// writes "npx -y scopus-mcp-server stdio" instead of a cache path.
const result = spawnSync(binary, process.argv.slice(2), {
  stdio: "inherit",
  env: { ...process.env, SCOPUS_MCP_LAUNCHER: "npx" },
  windowsHide: true,
});
if (result.error) {
  console.error(`scopus-mcp: ${result.error.message}`);
  process.exit(1);
}
process.exit(result.status === null ? 1 : result.status);

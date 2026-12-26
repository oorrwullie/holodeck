// Build a standalone server-only Worker; never registers or publishes a Site.
import { readFile, writeFile, mkdir } from "node:fs/promises";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

if (process.argv.length !== 3) throw new Error("Usage: node build.mjs NEW_OUTPUT_DIRECTORY");
const source = fileURLToPath(new URL(".", import.meta.url));
const out = resolve(process.argv[2]);
const tools = JSON.parse(await readFile(join(source, "tools.json"), "utf8"));
const marker = 'import tools from "./tools.json" with { type: "json" };';
const worker = await readFile(join(source,"worker.mjs"),"utf8");
if (!Array.isArray(tools) || tools.length === 0 || tools.length > 64 ||
    worker.split(marker).length !== 2) throw new Error("Invalid source or schema");
await mkdir(out, {mode:0o700});
await mkdir(join(out,"dist","server"), {recursive:true});
await writeFile(join(out,"dist","server","index.js"),worker.replace(marker,() => "const tools = "+JSON.stringify(tools)+";"),{flag:"wx"});
console.log("Built Worker; no Site registration, secrets or publication performed.");

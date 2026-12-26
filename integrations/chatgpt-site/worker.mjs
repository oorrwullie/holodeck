// Server-only Site adapter; build.mjs embeds the reviewed Go-generated manifest.
import tools from "./tools.json" with { type: "json" };

const LIMIT = 1 << 20;
const PATH = "/v1/tools/call";
const VERSION = "2026-07-28";
const encoder = new TextEncoder();
const names = new Set(tools.map(t => t.name));
const hex = bytes => Array.from(new Uint8Array(bytes), b => b.toString(16).padStart(2, "0")).join("");
const object = value => value !== null && typeof value === "object" && !Array.isArray(value);
const json = (value, status = 200) => new Response(JSON.stringify(value), {
  status, headers: {"Content-Type": "application/json", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"}
});
const rpc = (id, result) => json({jsonrpc: "2.0", id, result});
const rpcError = (id, code, message) => json({jsonrpc: "2.0", id, error: {code, message}});
const failure = text => ({isError: true, content: [{type: "text", text}]});
const uncertain = () => failure("Holodeck outcome unavailable. Preserve the original session, job, step or ticket identity; inspect or retry only identical inputs.");

async function boundedJSON(message) {
  const declared = message.headers.get("content-length");
  if (declared !== null && (!/^\d+$/.test(declared) || Number(declared) > LIMIT)) throw new Error("size");
  if (!message.body) throw new Error("body");
  const reader = message.body.getReader();
  const chunks = [];
  let total = 0;
  try {
    while (true) {
      const {done, value} = await reader.read();
      if (done) break;
      total += value.byteLength;
      if (total > LIMIT) {
        await reader.cancel();
        throw new Error("size");
      }
      chunks.push(value);
    }
  } finally {
    reader.releaseLock();
  }
  const bytes = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return JSON.parse(new TextDecoder("utf-8", {fatal: true}).decode(bytes));
}

function config(env) {
  const key = env.HOLODECK_SITE_SIGNING_KEY;
  if (typeof key !== "string" || !/^[0-9a-f]{64}$/.test(key) || /^0+$/.test(key)) throw new Error("key");
  if (typeof env.HOLODECK_SITE_ENDPOINT !== "string") throw new Error("endpoint");
  const url = new URL(env.HOLODECK_SITE_ENDPOINT);
  if (url.protocol !== "https:" || url.username || url.password || url.pathname !== PATH ||
      url.search || url.hash || url.href !== env.HOLODECK_SITE_ENDPOINT) throw new Error("endpoint");
  return {key, url: url.href};
}

// Exact-byte HMAC protocol shared with mcpbridge/site.go. Inputs are generated
// server-side; the model can never choose the target, signing identity or nonce.
export async function sign(key, stamp, nonce, body) {
  const secret = Uint8Array.from(key.match(/../g), s => parseInt(s, 16));
  const cryptoKey = await crypto.subtle.importKey("raw", secret, {name: "HMAC", hash: "SHA-256"}, false, ["sign"]);
  const digest = hex(await crypto.subtle.digest("SHA-256", body));
  const canonical = encoder.encode("holodeck-site-v1\nPOST\n" + PATH + "\n" + stamp + "\n" + nonce + "\n" + digest);
  return hex(await crypto.subtle.sign("HMAC", cryptoKey, canonical));
}

async function call(env, params, request, fetcher) {
  if (typeof env.HOLODECK_SITE_OWNER_ID !== "string" || !env.HOLODECK_SITE_OWNER_ID ||
      request.headers.get("oai-authenticated-user-id") !== env.HOLODECK_SITE_OWNER_ID)
    return failure("Site owner authorization required.");
  if (!object(params) || Object.keys(params).some(k => k !== "name" && k !== "arguments") ||
      !names.has(params.name) || (params.arguments !== undefined && !object(params.arguments)))
    return failure("Invalid Holodeck tool or arguments.");
  try {
    const {key, url} = config(env);
    const args = params.arguments ?? {};
    const body = encoder.encode(JSON.stringify({name: params.name, arguments: args}));
    if (body.byteLength > LIMIT) return failure("Tool request too large.");
    const stamp = String(Math.floor(Date.now() / 1000));
    const nonce = hex(crypto.getRandomValues(new Uint8Array(16)));
    const signature = await sign(key, stamp, nonce, body);
    const digest = hex(await crypto.subtle.digest("SHA-256", body));
    const response = await fetcher(url, {
      method: "POST", body, redirect: "error", cache: "no-store",
      signal: AbortSignal.timeout(50_000),
      headers: {"Content-Type": "application/json", "X-Holodeck-Timestamp": stamp,
                "X-Holodeck-Nonce": nonce, "X-Holodeck-Signature": signature, "X-Holodeck-Content-SHA256": digest}
    });
    if (!response.ok) {
      await response.body?.cancel();
      return uncertain();
    }
    const result = await boundedJSON(response);
    if (!object(result) || !Array.isArray(result.content) ||
        result.content.some(c => !object(c) || c.type !== "text" || typeof c.text !== "string") ||
        (result.isError !== undefined && typeof result.isError !== "boolean")) return uncertain();
    // Only return the supported MCP result fields; never forward HTTP headers,
    // upstream exception text, secrets, or cloud request context to the agent.
    const clean = {content: result.content.map(c => ({type:"text", text:c.text}))};
    if (result.structuredContent !== undefined) clean.structuredContent = result.structuredContent;
    if (result.isError !== undefined) clean.isError = result.isError;
    return clean;
  } catch {
    return uncertain();
  }
}

export async function handle(request, env, fetcher = fetch) {
  const url = new URL(request.url);
  if (url.pathname !== "/mcp" || url.search) return json({error:"Not found"}, 404);
  if (request.method !== "POST") return json({error:"Method not allowed"}, 405);
  if (request.headers.has("origin")) return json({error:"Forbidden"}, 403);
  if (request.headers.get("content-type")?.split(";")[0].trim().toLowerCase() !== "application/json")
    return json({error:"Unsupported content"}, 415);
  let msg;
  try { msg = await boundedJSON(request); }
  catch { return rpcError(null, -32700, "Invalid or oversized JSON"); }
  const id = object(msg) && (typeof msg.id === "string" ||
    (typeof msg.id === "number" && Number.isSafeInteger(msg.id))) ? msg.id : null;
  if (!object(msg) || msg.jsonrpc !== "2.0" || id === null || typeof msg.method !== "string")
    return rpcError(null, -32600, "Invalid request");
  // Public schema only: Sites can discover/list at publication without a
  // consumer identity. Every actual operation requires the exact Site owner.
  switch (msg.method) {
    case "server/discover": return rpc(id, {supportedVersions:[VERSION], capabilities:{tools:{}}});
    case "tools/list": return rpc(id, {tools});
    case "tools/call": return rpc(id, await call(env, msg.params, request, fetcher));
    default: return rpcError(id, -32601, "Method not found");
  }
}

export default {fetch: (request, env) => handle(request, env)};

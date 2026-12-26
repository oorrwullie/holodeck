import assert from "node:assert/strict";
import test from "node:test";
import {createHash, createHmac} from "node:crypto";
import {handle, sign} from "./worker.mjs";
import tools from "./tools.json" with {type:"json"};

const KEY = Buffer.from(Array.from({length:32}, (_,i)=>i)).toString("hex");
const env = {HOLODECK_SITE_OWNER_ID:"reviewed-owner", HOLODECK_SITE_SIGNING_KEY:KEY,
             HOLODECK_SITE_ENDPOINT:"https://approved.example/v1/tools/call"};
const message = (method, params) => ({jsonrpc:"2.0", id:1, method, params});
const request = (msg, owner = env.HOLODECK_SITE_OWNER_ID, headers = {}) => new Request("https://private-site.example/mcp", {
    method:"POST", headers:{"content-type":"application/json", ...(owner ? {"oai-authenticated-user-id":owner}:{}), ...headers},
    body: JSON.stringify(msg)
});
const operation = message("tools/call",{name:"holodeck_run",arguments:{
    sandbox_id:"e".repeat(32), generation:1, step_id:"test-001", argv:["go","test","./..."]
}});
const never = () => { throw new Error("unexpected fetch"); };
const result = async (req, cfg=env, fetcher=never) => (await (await handle(req,cfg,fetcher)).json()).result;

test("canonical signature matches Go test vector", async ()=>{
    const data=new TextEncoder().encode('{"name":"holodeck_capabilities","arguments":{}}');
    assert.equal(await sign(KEY,"1800000000","0123456789abcdef0123456789abcdef",data),
        "e680608b2914843147010fd07af582cf06aa749d399deb93bbcb94d1e8d77060");
});

test("schema discovery works without credentials; execution does not",async ()=>{
    assert.deepEqual((await result(request(message("server/discover"),null),{})).supportedVersions,["2026-07-28"]);
    assert.deepEqual((await result(request(message("tools/list"),null),{})).tools,tools);
    let calls=0;
    const forbidden=()=>{calls++;throw Error("must not fetch");};
    for(const owner of [null,"other"]) {
        assert.equal((await result(request(operation,owner),env,forbidden)).isError,true);
    }
    assert.equal((await result(request(operation),{...env,HOLODECK_SITE_OWNER_ID:""},forbidden)).isError,true);
    assert.equal(calls,0);
    assert.equal((await handle(request(operation,env.HOLODECK_SITE_OWNER_ID,{origin:"https://wrong.example"}),env,forbidden)).status,403);
    assert.equal(calls,0);
});

test("canonical owner call is signed, bounded, and correlated without caller-controlled target",async ()=>{
    const requests=[];
    const gateway=async (url, options)=>{
        assert.equal(url,env.HOLODECK_SITE_ENDPOINT);
        assert.equal(options.method,"POST");
        assert.equal(options.redirect,"error");
        assert.equal(options.cache,"no-store");
        assert.ok(options.signal);
        const body=Buffer.from(options.body);
        assert.deepEqual(JSON.parse(body),{name:operation.params.name,arguments:operation.params.arguments});
        const digest=createHash("sha256").update(body).digest("hex");
        const stamp=options.headers["X-Holodeck-Timestamp"];
        const nonce=options.headers["X-Holodeck-Nonce"];
        assert.match(nonce,/^[0-9a-f]{32}$/);
        assert.equal(options.headers["X-Holodeck-Content-SHA256"],digest);
        const sig=createHmac("sha256",Buffer.from(KEY,"hex")).update(
            ["holodeck-site-v1","POST","/v1/tools/call",stamp,nonce,digest].join("\n")).digest("hex");
        assert.equal(options.headers["X-Holodeck-Signature"],sig);
        assert.equal(options.headers["oai-authenticated-user-id"],undefined);
        requests.push(nonce);
        return Response.json({content:[{type:"text",text:"ticket"}],structuredContent:{operation_id:"a".repeat(32)}});
    };
    assert.deepEqual(await result(request(operation),env,gateway),{content:[{type:"text",text:"ticket"}],structuredContent:{operation_id:"a".repeat(32)}});
    await result(request(operation),env,gateway);
    assert.notEqual(requests[0],requests[1]);
});

test("unknown tools, caller routing inputs, invalid endpoint, key, oversized or uncertain responses fail closed",async ()=>{
    let calls=0;
    const count=()=>{calls++;throw Error("secret must not surface");};
    for(const params of [{name:"host_exec"},{...operation.params,url:"https://evil.example"}]) {
        assert.equal((await result(request(message("tools/call",params)),env,count)).isError,true);
    }
    for(const cfg of [
        {...env,HOLODECK_SITE_ENDPOINT:"http://approved.example/v1/tools/call"},
        {...env,HOLODECK_SITE_ENDPOINT:env.HOLODECK_SITE_ENDPOINT+"?x=1"},
        {...env,HOLODECK_SITE_SIGNING_KEY:"0".repeat(64)}
    ]) assert.equal((await result(request(operation),cfg,count)).isError,true);
    assert.equal(calls,0);
    const huge=message("tools/call",{name:"holodeck_run",arguments:{data:"x".repeat(1<<20)}});
    assert.ok((await (await handle(request(huge),env,count)).json()).error);
    assert.equal(calls,0);
    for(const fetcher of [count,()=>new Response("upstream private error",{status:502}),
        ()=>new Response("x".repeat((1<<20)+1)),()=>Response.json({content:[{type:"image",data:"anything"}]})]) {
        const r=await result(request(operation),env,fetcher);
        assert.equal(r.isError,true);
        assert.match(r.content[0].text,/Preserve the original/);
        assert.doesNotMatch(r.content[0].text,/secret must not surface|upstream private error/);
    }
    assert.equal(calls,1); // no implicit retry
});

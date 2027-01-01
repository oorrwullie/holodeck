"use strict";
const {test} = require("node:test");
const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "page.js"), "utf8");

async function click(decision, {passkey, finish}) {
  let handler;
  const buttons = ["approved", "denied", "enroll"].map(value => ({
    dataset: {decision: value}, disabled: false,
    addEventListener(_, callback) { if (value === decision) handler = callback; }
  }));
  const result = {textContent: ""};
  const requests = [];
  const credential = {toJSON: () => ({id: "fixture"})};
  runInNewContext(script, {
    document: {
      querySelectorAll: () => buttons,
      getElementById(id) {
        if (id === "result") return result;
        if (id === "request") return {textContent:"fixture"};
        return null;
      }
    },
    PublicKeyCredential: {
      parseCreationOptionsFromJSON: value => value,
      parseRequestOptionsFromJSON: value => value
    },
    navigator: {credentials: {
      create: async () => passkey ? credential : null,
      get: async () => passkey ? credential : null
    }},
    fetch: async (path, options) => {
      requests.push({path, body:JSON.parse(options.body)});
      if (path === "/begin") return {ok:true, json:async () => ({session:"session",options:{publicKey:{}}})};
      return finish();
    }
  });
  await handler();
  return {result:result.textContent, buttons, requests};
}

test("a lost finish response leaves all choices disabled and reports uncertainty", async () => {
  for (const decision of ["approved", "denied", "enroll"]) {
    const outcome = await click(decision, {passkey:true, finish:async () => {throw Error("lost response");}});
    assert.match(outcome.result, /Outcome unconfirmed/);
    assert.match(outcome.result, /may have been recorded/);
    assert.ok(outcome.buttons.every(button => button.disabled));
    assert.equal(outcome.requests[0].body.decision, decision);
    assert.deepEqual(outcome.requests[1], {path:"/finish", body:{session:"session",credential:{id:"fixture"}}});
  }
});

test("only a confirmed recorded receipt reports success", async () => {
  const success = await click("approved", {passkey:true, finish:async () => ({ok:true,json:async () => ({status:"recorded"})})});
  assert.match(success.result, /^Recorded\./);
  assert.ok(success.buttons.every(button => button.disabled));
  for (const response of [{ok:false}, {ok:true,json:async () => ({})}, {ok:true,json:async () => {throw Error("invalid JSON");}}]) {
    const outcome = await click("approved", {passkey:true, finish:async () => response});
    assert.match(outcome.result, /Outcome unconfirmed/);
    assert.ok(outcome.buttons.every(button => button.disabled));
  }
});

test("a cancelled passkey prompt before finish may retry without implying a durable action", async () => {
  const outcome = await click("approved", {passkey:false, finish:async () => assert.fail("finish must not run")});
  assert.match(outcome.result, /No final decision submitted/);
  assert.ok(outcome.buttons.every(button => !button.disabled));
  assert.equal(outcome.requests.length, 1);
});

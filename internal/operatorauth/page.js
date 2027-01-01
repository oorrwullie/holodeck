"use strict";
async function post(path, body) {
  const response = await fetch(path, {method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(body),credentials:"same-origin",cache:"no-store"});
  if (!response.ok) throw new Error("Authorization rejected or expired.");
  return response.json();
}
const decode = value => Uint8Array.from(atob(value.replace(/-/g,"+").replace(/_/g,"/")), c=>c.charCodeAt(0));
const encode = value => btoa(String.fromCharCode(...new Uint8Array(value))).replace(/\+/g,"-").replace(/\//g,"_").replace(/=+$/,"");
function optionsFromJSON(options, registration) {
  const p=options.publicKey;
  if (registration && PublicKeyCredential.parseCreationOptionsFromJSON) return PublicKeyCredential.parseCreationOptionsFromJSON(p);
  if (!registration && PublicKeyCredential.parseRequestOptionsFromJSON) return PublicKeyCredential.parseRequestOptionsFromJSON(p);
  p.challenge=decode(p.challenge);
  if (registration) p.user.id=decode(p.user.id);
  for (const item of p.allowCredentials || p.excludeCredentials || []) item.id=decode(item.id);
  return p;
}
function serialize(credential) {
  if (credential.toJSON) return credential.toJSON();
  const r=credential.response, response={clientDataJSON:encode(r.clientDataJSON)};
  for (const k of ["attestationObject","authenticatorData","signature","userHandle"]) if(r[k]) response[k]=encode(r[k]);
  if(r.getTransports) response.transports=r.getTransports();
  return {id:credential.id,rawId:encode(credential.rawId),type:credential.type,response,clientExtensionResults:credential.getClientExtensionResults(),authenticatorAttachment:credential.authenticatorAttachment};
}
for (const button of document.querySelectorAll("button[data-decision]")) button.addEventListener("click",async()=>{
  const buttons=document.querySelectorAll("button"), result=document.getElementById("result");
  for(const b of buttons) b.disabled=true;
  let finishAttempted=false;
  try {
    const decision=button.dataset.decision, input=document.getElementById("secret");
    const begin=await post("/begin",{request:document.getElementById("request")?.textContent || "",decision,secret:input?.value || ""});
    if(input) input.value="";
    const registration=decision==="enroll", publicKey=optionsFromJSON(begin.options,registration);
    const credential=await (registration?navigator.credentials.create({publicKey}):navigator.credentials.get({publicKey}));
    if(!credential) throw new Error("No passkey.");
    const payload={session:begin.session,credential:serialize(credential)};
    finishAttempted=true;
    const receipt=await post("/finish",payload);
    if(receipt?.status!=="recorded") throw new Error("Unconfirmed receipt.");
    result.textContent="Recorded. You may return to ChatGPT.";
  } catch(e) {
    if(finishAttempted) {
      result.textContent="Outcome unconfirmed. The action may have been recorded. Return to ChatGPT to reconcile the original request, or contact the administrator for enrollment. Do not submit a new decision until verified.";
    } else {
      result.textContent="No final decision submitted. Retry from this page if the request remains valid.";
      for(const b of buttons) b.disabled=false;
    }
  }
});

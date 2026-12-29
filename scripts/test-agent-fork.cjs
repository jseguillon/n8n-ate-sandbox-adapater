// Run via kubectl exec in the stock n8n 3.5.4 pod. Use a fresh agent scope.
const fs = require('node:fs');
const assert = require('node:assert/strict');
const file = '/usr/local/lib/node_modules/n8n/dist/modules/agents/agent-sandbox-runtime.service.js';
const source = fs.readFileSync(file, 'utf8');
const load = require('node:module').createRequire(file);
const apiTypes = load('@n8n/api-types');
const uuid = load('uuid');
const seed = require('node:crypto').randomUUID();
const parts = source.slice(source.indexOf('const WORKSPACE_SANDBOX_NAMESPACE'), source.indexOf('let AgentSandboxRuntimeService'));
const acquire = source.slice(source.indexOf('async acquireWorkspaceSandbox'), source.indexOf('async acquireKnowledgeSandbox'));
const runtime = require('node:vm').runInNewContext(parts + ';({' + acquire + '})', {uuid_1: uuid, api_types_1: apiTypes});
runtime.agentsConfig = { sandboxEgressPolicy: 'opt-in' };
runtime.instanceSettings = { instanceId: seed };
runtime.sandboxSettingsService = { getProvider: () => 'n8n-sandbox' };
runtime.acquireSandboxByIdentity = async (_project, _agent, _provider, _name, id, enabled) => ({id, enabled});
const base = process.env.N8N_SANDBOX_SERVICE_URL + '/sandboxes';

async function request(path, method = 'GET', body) {
 const response = await fetch(base + path, { method, headers: {
 'X-Api-Key': process.env.N8N_SANDBOX_SERVICE_API_KEY, 'Content-Type': 'application/json'
 }, body: body && JSON.stringify(body), signal: AbortSignal.timeout(120000) });
 const text = await response.text();
 if (method === 'GET') return response.status;
 if (!response.ok) throw Error(method + ' ' + response.status + ' ' + text.slice(0,350));
 return text;
}
async function test() {
 let previous;
 for (const [step, sandboxEgress] of [true,false,true,false].entries()) {
 const {id, enabled} = await runtime.acquireWorkspaceSandbox('probe', seed, 'a'.repeat(64), {sandboxEgress});
 assert.equal(enabled, sandboxEgress, String(apiTypes.resolveAgentSandboxEgressEnabled));
 const egress = enabled ? 'public' : 'none';
 const row = JSON.parse(await request('', 'POST', {id, egress}));
 assert.equal(row.id, id);
 assert.equal(row.egress, egress);
 const probe = `const fs=require("fs"),p="/home/user/workspace/probe-${seed}";
 if ((fs.existsSync(p)?fs.readFileSync(p,"utf8"):"0")!=="${step}") throw Error("missing previous marker");
 fs.writeFileSync(p,"${step+1}");
 async function check(host){try{return (await fetch(host,{signal:AbortSignal.timeout(6500)})).status}catch(e){return e.cause?.code||e.name}}
 (async()=>{const allowed=await check("https://registry.npmjs.org/-/ping");const other=await check("https://example.com");
 console.log("network",allowed,other); if((allowed===200)!==${enabled} || other===200)process.exitCode=1;})();`;
 const log = await request('/'+id+'/executions','POST',{command:"node -e '"+probe+"'",timeout_ms:20000});
 console.log(step,egress,id,log.slice(-600));
 assert.match(log,/"type":"exit".*"exit_code":0/);
 if(previous){
 for(let i=0;i<35 && await request('/'+previous)===200;i++) await new Promise(resolve=>setTimeout(resolve,1000));
 assert.equal(await request('/'+previous),404);
 console.log('PASS previous sandbox removed');
 }
 previous=id;
 }
}
// Keep all switches on one runner without restarting pods or losing their inventories.
async function runForkTest() {
 const runners = process.env.N8N_SANDBOX_SERVICE_URL + '/admin/runners';
 const headers = {'X-Api-Key': process.env.N8N_SANDBOX_SERVICE_API_KEY};
 const response = await fetch(runners, {headers});
 assert.equal(response.status, 200);
 const {runners: ready} = await response.json();
 assert.ok(ready.length > 0 && ready.every(runner => runner.healthy && !runner.cordoned));
 const cordons = [];
 try {
  for (const runner of ready.slice(1)) {
   const url = runners + '/' + encodeURIComponent(runner.id) + '/cordon';
   const result = await fetch(url, {method: 'PUT', headers});
   assert.ok(result.ok, 'Cannot cordon runner ' + runner.id);
   cordons.push(url);
  }
  await test();
 } finally {
  for (const url of cordons) {
   const result = await fetch(url, {method: 'DELETE', headers});
   assert.ok(result.ok, 'Cannot restore runner admission');
  }
 }
}
runForkTest().catch(error => { console.error(error.message); process.exitCode = 1; });

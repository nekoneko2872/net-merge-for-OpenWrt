const assert = require('node:assert/strict');
const fs = require('node:fs'), vm = require('node:vm');
const src=fs.readFileSync(require('node:path').join(__dirname, '../files/net-merge.js'),'utf8');
const read=src.slice(0,src.indexOf('return view.extend({'));
const fake=(grants,initial)=>{
 const calls=[],polls=[],C={confirm:true,now:0,reads:0};
 let actual=initial,offline=false,reply={ok:true},actionWait=null;
 class Clock extends Date {static now(){return C.now;}}
 const sandbox = {_,E,Date:Clock,poll:{add:(f)=>polls.push(f)},document:{hidden:false},window:{confirm:(m)=>{C.message=m;return C.confirm;}},rpc:{declare:({method})=>(...param)=>{
  if(method==='update_status'){
   C.reads++;
   if(offline)return Promise.reject(Error('offline'));
   return Promise.resolve(actual);
  }
  calls.push([method,...param]);return actionWait||Promise.resolve(reply);
 }}};
 function _(m){return m;}
 function E(tag,attrs={},children=[]){return {tag,attrs,children,disabled:false,textContent:''};}
 vm.createContext(sandbox);
 vm.runInContext("String.prototype.format=function(...a){let i=0;return this.replace(/%s/g,()=>a[i++]);};"+read+";globalThis.makePanel=updatePanel",sandbox);
 const panel=sandbox.makePanel(initial,grants);
 const [heading,label,versions,checked,cadence,actions,note]=panel.children;
 const [check,,install]=actions.children;
 return {calls,check,install,versions,checked,note,C,label,tick:async dt=>{C.now+=dt;await polls[0]();},refresh:async()=>{C.now+=60000;await polls[0]();},state:x=>{actual=x;},offline:x=>offline=x,reply:x=>reply=x,wait:x=>actionWait=x};
};
const ready={phase:'ready',installed:'1.0.0-r1',latest:'1.1.0-r1',ticket:'opaque-A',checked:123};
(async()=>{
 const idle=fake([true,true],ready);
 await idle.tick(59000);assert.equal(idle.C.reads,0);await idle.tick(1000);assert.equal(idle.C.reads,1);
 const busy=fake([true,true],{...ready,phase:'installing'});await busy.tick(2000);assert.equal(busy.C.reads,1);
 busy.state({...ready,phase:'installed',runtime:'unconfirmed'});await busy.tick(2000);assert.match(busy.label.textContent,/recovery was not confirmed/);assert(busy.install.disabled);
 const ro=fake([false,false],ready);
 assert(ro.check.disabled&&ro.install.disabled);
 await ro.install.attrs.click(); assert.equal(ro.calls.length,0);
 const c=fake([true,true],ready);
 assert(!c.check.disabled&&!c.install.disabled&&c.versions.textContent.includes('1.1.0-r1'));
 c.C.confirm=false;await c.install.attrs.click();assert.equal(c.calls.length,0);
 c.C.confirm=true;c.state({...ready,phase:'installing'});let release;c.wait(new Promise(r=>release=r));
 const first=c.install.attrs.click(),dupe=c.install.attrs.click();assert.equal(c.calls.length,1);assert(c.install.disabled&&c.check.disabled);
 assert.deepEqual(c.calls[0],['update_install','opaque-A']);assert(c.C.message.includes('1.1.0-r1'));
 release({ok:true});await Promise.all([first,dupe]);assert(c.install.disabled&&c.check.disabled);
 c.state({...ready,phase:'installed'});await c.refresh();assert(c.label.textContent.includes('installed')&&!c.check.disabled&&c.install.disabled);
 c.offline(true);await c.refresh();assert(c.check.disabled&&c.install.disabled); assert.match(c.label.textContent,/unavailable/);
 const d=fake([true,false],ready);assert(!d.check.disabled&&d.install.disabled);
 await d.check.attrs.click();assert.deepEqual(d.calls,[['update_check']]);
 const bad=fake([true,true],{phase:'constructor',ticket:'bad',latest:'bad'});assert(bad.install.disabled);assert(bad.check.disabled);
 const unknown=fake([true,true],{phase:'unknown'});assert(!unknown.check.disabled&&unknown.install.disabled);
 const noTicket=fake([true,true],{phase:'ready',latest:'1.0.0-r1'});assert(noTicket.install.disabled);
 const error=fake([true,true],{phase:'error',error:'<test>'});assert.match(error.label.textContent,/<test>/);assert(error.install.disabled);
 console.log('update panel: read-only ACL, scoped grants, explicit confirmation/ticket, duplicate submit, installation state, success, RPC loss, empty/unknown states OK');
})().catch(e=>{console.error(e);process.exit(1);});

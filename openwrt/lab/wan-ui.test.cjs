'use strict';
const assert = require('node:assert/strict'), fs = require('node:fs'), vm = require('node:vm');
const source = fs.readFileSync(require('node:path').join(__dirname, '../files/net-merge.js'), 'utf8');
const sandbox = { _: s=>s, rpc:{declare:()=>()=>undefined} };
vm.createContext(sandbox);
vm.runInContext(source.slice(0,source.indexOf('return view.extend({')) +
	';globalThis.f={configuredOffload,capNote,diagnosticText,conflictingWAN}', sandbox);
const {configuredOffload,capNote,diagnosticText,conflictingWAN} = sandbox.f;
const devices = {usb:'wwan0',alias:'wwan0',v6usb:'wwan0',dsl:'eth1'};
const rows=[{id:'one', enabled:true,v4:'usb',v6:'v6usb'},
	{id:'two',enabled:true,v4:'dsl',v6:'up6'},
	{id:'three',enabled:false,v4:'dormant'}];
const conflict=(id, value,v6=true)=>conflictingWAN(id,value,rows,v6,n=>devices[n]);
assert.equal(conflict('one','v6usb'),'');             // allowed dual-stack same slot
assert.equal(conflict('two','alias'),'usb');          // two logical names same L3
assert.equal(conflict('one','up6'),'up6');            // duplicate IPv6 identity, L3 unknown
assert.equal(conflict('one','up6',false),'');
assert.equal(conflict('two','unplugged'),'');         // don't infer device
assert.equal(conflict('two','dormant'),'');           // disabled slot ignored
assert.equal(configuredOffload(null),'unknown');
assert.equal(configuredOffload({}),'off');
assert.equal(configuredOffload({flow_offloading:'on'}),'software');
assert.equal(configuredOffload({flow_offloading:'1',flow_offloading_hw:'1'}),'hardware');
assert.equal(configuredOffload({flow_offloading:'?',flow_offloading_hw:'1'}),'unknown');
assert.equal(capNote('software',[{Capped:false}]),'');
assert.match(capNote('unknown',[{Capped:true}]),/Could not verify/);
const notes=diagnosticText({Name:'wwan',IPv4Policy:'standby',Probe:[
	{State:'no-path',Misses:0,RTT:0,Jitter:0,LastOK:0},{State:'up',RTT:10.7,Jitter:1.9,Misses:1,LastOK:1700000000}]});
assert.match(notes,/Standby priority/); assert.match(notes,/IPv4: No usable path/);
assert.match(notes,/IPv6: Up · RTT 10.7 ms · Jitter 1.9 ms · Consecutive misses: 1/);
console.log('WAN UI: dual stack, aliases, missing WANs, offload warnings and health reasons OK');

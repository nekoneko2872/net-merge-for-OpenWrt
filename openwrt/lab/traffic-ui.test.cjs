'use strict';
// Run the real view with small adapters for rpcd, UCI, LuCI form widgets and DOM.
const assert = require('node:assert/strict');
const fs = require('node:fs'), vm = require('node:vm'), path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, '../files/net-merge.js'), 'utf8');
const nodes = [], fields = new Map(), config = new Map(), polls = [];
function E(tag, attrs = {}, children = []) {
	const n = { tag, attrs, children, textContent: '', open: false, hidden: false,
		pointWrites: 0, setAttribute(k, v) { if (k === 'points') this.pointWrites++; attrs[k] = String(v); },
		appendChild(child) { children.push(child); child.parentNode = this; },
		remove() { const siblings = this.parentNode.children; siblings.splice(siblings.indexOf(this), 1); } };
	for (const c of children) if (c && typeof c === 'object') c.parentNode = n;
	nodes.push(n);
	return n;
}
class Option {
	constructor(tab, key, label) { Object.assign(this, { tab, key, label, choices: [] }); }
	depends() {}
	value(k) { this.choices.push(k); }
}
class Section {
	tab() {}
	taboption(tab, type, key, label) {
		const option = new Option(tab, key, label);
		fields.set(key, option);
		return option;
	}
	option(type, key, label) { return this.taboption(null, type, key, label); }
}
class FormMap {
	section() { return new Section(); }
	parse() { return Promise.resolve(); }
	render() { return Promise.resolve(E('form')); }
}
const status = { running: true, counts: true, connlimit: false, time: 1, links: [{
	Name: 'wan', Live: true, Rate: [1250, 125000000], Capacity: [125000, 0], Bytes: [1250000000000, 15],
	Load: 0, Connections: 1, Share: 1024, Probe: [], IPv4Policy: 'adaptive'
}] };
const sandbox = {
	_: s => s, view: { extend: v => v }, E, document: { createElementNS: (ns, tag) => E(tag) },
	L: { hasViewPermission: () => true }, poll: { add: fn => polls.push(fn) },
	network: { getNetworks: async () => [] }, uci: { load: async () => {}, get: (c, s, k) => config.get(k) },
	rpc: { declare: ({method}) => async () => method === 'status' ? status : {} },
	form: { Map: FormMap, NamedSection: Section, GridSection: Section, MultiValue: Option, Value: Option,
		ListValue: Option, Flag: Option, DynamicList: Option }
};
vm.createContext(sandbox);
vm.runInContext("String.prototype.format = function(...a){let i=0; return this.replace(/%s/g,()=>a[i++]);};", sandbox);
const ui = vm.runInContext('(function(){' + source + '})()', sandbox);
const text = title => nodes.find(n => n.attrs['data-title'] === title).textContent;
const checkFor = msg => nodes.some(n => String(n.textContent).includes(msg) ||
	n.children.some(c => typeof c === 'string' && c.includes(msg)));
(async () => {
	async function open() { nodes.length = polls.length = 0; await ui.render(await ui.load()); }
	await open();
	const field = fields.get('traffic_unit');
	assert.equal(field.tab, 'advanced');
	assert.equal(field.default, 'auto');
	assert.deepEqual(field.choices, ['auto', 'TB', 'GB', 'MB', 'mixed']);
	for (const [mode, want] of [
		[undefined, '1.25 TB'], ['TB', '1.25 TB'], ['GB', '1250 GB'], ['MB', '1250000 MB'],
		['mixed', '1 TB 250 GB'], ['unexpected', '1.25 TB']
	]) {
		config.set('traffic_unit', mode);
		if (mode) await open(); // A fresh view uses the saved UCI preference.
		assert.equal(text('Received'), want);
		assert.equal(text('Sent'), '15 B');  // nonzero traffic must not read 0.00 TB
		assert.equal(text('Download'), '10 kbit/s');
		assert.equal(text('Upload'), '1 Gbit/s');
		assert.equal(text('Estimated down / up'), '1 Mbit/s / 0 bit/s');
		assert(checkFor('Peak 1 Gbit/s'));
		assert(!checkFor('CPU') && !checkFor('RSS') && !checkFor('planned IPv4 share is not') && !checkFor('periodic checks only'));
	}
	const details = nodes.find(n => n.tag === 'details' && n.attrs.toggle);
	details.open = true; details.attrs.toggle();
	assert(checkFor('UDP session limit: periodic checks only.'));
	status.links[0].Rate = [0, 0]; status.links[0].Bytes = [0, 1000005000000]; status.time++;
	config.set('traffic_unit', 'mixed');
	await open();
	assert.equal(text('Received'), '0 B'); assert.equal(text('Sent'), '1 TB 5 MB');
	assert(checkFor('Peak 0 bit/s'));
	const netPoll = polls[0];
	status.error = 'WAN initialization failed';
	await netPoll(); assert(checkFor(status.error));
	delete status.error; config.set('traffic_unit', 'GB'); status.links[0].Bytes = [999, 1000];
	await netPoll(); assert.equal(text('Received'), '999 B'); assert.equal(text('Sent'), '1 kB');
	const lines = nodes.filter(n => n.tag === 'polyline');
	for (let i = 0; i < 59; i++) { status.time++; await netPoll(); }
	const writes = lines.reduce((t, line) => t + line.pointWrites, 0);
	assert.equal(writes, 120); // both 60-point lines are now drawn
	for (let i = 0; i < 60; i++) { status.time++; await netPoll(); }
	assert.equal(lines.reduce((t, line) => t + line.pointWrites, 0), writes); // zero more SVG writes while flat
	status.links[0].Rate = [0, 125000]; status.time++; await netPoll();
	assert(checkFor('Peak 1 Mbit/s')); assert.match(lines[1].attrs.points, /595,2.0$/);
	const table = nodes.find(n => n.attrs.class === 'table');
	const activeRows = () => Array.from(table.children.slice(1), row => row.children[0].textContent);
	status.links.push({...status.links[0], Name: 'usb'}); await netPoll(); assert.deepEqual(activeRows(), ['wan','usb']);
	status.links[0] = {...status.links[0], Name: 'wan2'}; await netPoll(); assert.deepEqual(activeRows(), ['usb','wan2']);
	status.links = []; await netPoll(); assert.deepEqual(activeRows(), []);
	const logPanel = nodes.find(n => n.tag === 'details' && n.children[0].children.includes('Log'));
	status.log = ['first entry']; await netPoll(); assert.equal(logPanel.children[1].textContent, '');
	logPanel.open = true; logPanel.attrs.toggle(); assert.equal(logPanel.children[1].textContent, 'first entry');
	status.log.push('next entry'); await netPoll(); assert.equal(logPanel.children[1].textContent, 'first entry\nnext entry');
	console.log('traffic UI: units, peak graph, flat-window redraw suppression, WAN replacement, lazy log, diagnostics and errors OK');
})().catch(e => { console.error(e); process.exitCode = 1; });

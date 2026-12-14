'use strict';
'require view';
'require form';
'require rpc';
'require uci';
'require ui';
'require poll';
'require network';

const status = rpc.declare({ object: 'net-merge', method: 'status', reject: true });
const measure = rpc.declare({ object: 'net-merge', method: 'measure', reject: true });
const reset = rpc.declare({ object: 'net-merge', method: 'reset', reject: true });
const rate = v => (v / 125000).toFixed(2) + ' Mbit/s';
const size = v => (v / 1048576).toFixed(2) + ' MiB';
function capabilityNotes(d) {
	if (!d.running || d.error) return d.error || '';
	const notes = [];
	if (!d.counts) {
		notes.push(d.manual ? _('Connection counters unavailable') :
			_('Connection counters unavailable. Using bandwidth, load and RTT.'));
	} else if (d.count_source && d.count_source !== 'netlink') {
		notes.push(_('Connection counters sampled from') + ' ' + d.count_source);
	}
	if (d.connlimit === false) {
		notes.push(d.counts ? _('No connlimit. UDP budget checked periodically, bursts may exceed it.') :
			_('No connlimit or counters. UDP session budget disabled.'));
	}
	if (d.kernel_timeout) notes.push(_('Custom UDP timeout unavailable. Using kernel defaults.'));
	return notes.join(' / ');
}
function set(node, value) {
	if (node.textContent !== String(value))
		node.textContent = value;
}

function graph() {
	const ns = 'http://www.w3.org/2000/svg';
	const svg = document.createElementNS(ns, 'svg');
	svg.setAttribute('viewBox', '0 0 600 100');
	svg.setAttribute('width', '100%');
	svg.setAttribute('role', 'img');
	svg.setAttribute('aria-label', _('Download and upload history'));
	const lines = ['#0099cc', '#dc7500'].map(color => {
		const line = document.createElementNS(ns, 'polyline');
		line.setAttribute('fill', 'none');
		line.setAttribute('stroke', color);
		line.setAttribute('stroke-width', '2');
		svg.appendChild(line);
		return line;
	});
	const history = [];
	const peak = E('small');
	return {
		node: E('div', {}, [svg, peak]),
		update(pair) {
			history.push(pair);
			if (history.length > 60) history.shift();
			const top = Math.max(1, ...history.map(p => Math.max(...p)));
			lines.forEach((line, d) => line.setAttribute('points', history.map((p, i) =>
				((60 - history.length + i) * 10 + 5) + ',' + (98 - 96 * p[d] / top).toFixed(1)).join(' ')));
			set(peak, _('Blue: download. Orange: upload. Peak') + ' ' + rate(top));
		}
	};
}

return view.extend({
	load() {
		return Promise.all([uci.load('net-merge'), network.getNetworks(), L.resolveDefault(status(), {})]);
	},

	render(data) {
		const m = new form.Map('net-merge', _('Net Merge'));
		const s = m.section(form.NamedSection, 'main', 'global', _('Settings'));
		s.tab('basic', _('General Settings'));
		s.tab('advanced', _('Advanced Settings'));
		const field = (tab, type, key, title, def, datatype, hint) => {
			const o = s.taboption(tab, type, key, title, hint);
			if (def != null) {
				o.default = String(def);
				o.rmempty = false;
			}
			if (datatype) o.datatype = datatype;
			return o;
		};
		for (const [key, title, def] of [
			['enabled', _('Enable'), 0], ['autostart', _('Start at boot'), 0],
			['failover', _('Failover'), 1], ['auto_pause', _('Auto Pause'), 0],
			['game', _('Game Mode (prefer low latency for UDP)'), 0],
			['ipv6', _('IPv6 (match the source prefix to its WAN)'), 0]
		]) field('basic', form.Flag, key, title, def);
		const mode = field('basic', form.ListValue, 'mode', _('Load balancing'), 'auto');
		mode.value('auto', _('Automatic'));
		mode.value('manual', _('Manual'));
		field('basic', form.Value, 'lan', _('LAN networks'), 'lan', null,
			_('Space-separated logical networks. Configure WAN interfaces and masquerading in OpenWrt first.'));
		for (const [key, title, def, type] of [
			['probe', _('IPv4 TCP probe'), '1.1.1.1:443', 'ip4addrport'],
			['alternate', _('Alternate IPv4 probe'), '8.8.8.8:443', 'ip4addrport'],
			['probe6', _('IPv6 TCP probe'), '[2606:4700:4700::1111]:443', 'ipaddrport(1)'],
			['interval', _('Probe interval (s)'), 5, 'range(2,60)'],
			['misses', _('Failures before switching'), 3, 'range(1,8)'],
			['mtu', _('Route MTU (0 for automatic)'), 0, 'or(0,range(1280,9000))'],
			['udp_max', _('UDP session budget'), 2048, 'range(16,65535)'],
			['udp_timeout', _('UDP timeout (s)'), 60, 'range(10,600)']
		]) field('advanced', form.Value, key, title, def, type);
		field('advanced', form.Value, 'server', _('Reference server (IPv4:port)'), null, 'ip4addrport',
			_('Manual HTTP test. Transfers up to 8 MiB each way per WAN. Save and apply the server before testing.'));

		const w = m.section(form.GridSection, 'uplink', _('WAN interfaces'),
			_('Lower priority numbers are preferred. Set a limit to 0 for unlimited. Limits use packet policing.'));
		w.anonymous = true;
		w.addremove = true;
		function option(type, key, title, def, datatype, modal) {
			const o = w.option(type, key, title);
			o.modalonly = !!modal;
			if (def != null) { o.default = String(def); o.rmempty = false; }
			if (datatype) o.datatype = datatype;
			return o;
		}
		option(form.Flag, 'enabled', _('Enable'), 1);
		const wan = option(form.ListValue, 'network', _('Network'));
		wan.rmempty = false;
		const wan6 = option(form.ListValue, 'network6', _('IPv6 network'), null, null, true);
		wan6.value('', _('Same network'));
		data[1].forEach(n => {
			const name = n.getName();
			if (name !== 'loopback') { wan.value(name); wan6.value(name); }
		});
		const slot = option(form.Value, 'slot', _('Stable slot'), null, 'range(1,16)');
		slot.rmempty = false;
		for (const o of [slot, wan]) {
			o.validate = function(id, value) {
				const duplicate = w.cfgsections().some(other => other !== id && this.formvalue(other) === value);
				return duplicate ? _('Choose a unique value.') : true;
			};
		}
		option(form.Value, 'weight', _('Weight'), 1, 'range(1,1000)');
		option(form.Value, 'priority', _('Priority'), 1, 'range(1,255)');
		option(form.Value, 'down', _('Download limit (Mbit/s)'), 0, 'range(0,100000)', true);
		option(form.Value, 'up', _('Upload limit (Mbit/s)'), 0, 'range(0,100000)', true);
		option(form.Value, 'probe', _('Custom IPv4 probe'), null, 'ip4addrport', true);
		option(form.Value, 'profile', _('Link identity (change when switching providers)'), null, 'uciname', true);

		const state = E('strong'), totals = E('p'), warn = E('p'), logs = E('pre');
		const plot = graph();
		const columns = [_('WAN'), _('Status'), _('Download'), _('Upload'), _('RTT'), _('Load'),
			_('Connections'), _('Received'), _('Sent'), _('Estimated down / up'), _('New flows')];
		const table = E('div', { 'class': 'table' },
			[E('div', { 'class': 'tr table-titles' }, columns.map(c => E('div', { 'class': 'th' }, [c])))]);
		const rows = new Map();
		let busy = false, last = null;
		const buttons = [];
		const action = (label, method) => {
			const button = E('button', { 'class': 'btn cbi-button cbi-button-action', type: 'button',
				click: ui.createHandlerFn(this, () => method().then(refresh).catch(e => ui.addNotification(null, E('p', {}, [e.message])))) }, [label]);
			buttons.push(button);
			return button;
		};
		const panel = E('div', { 'class': 'cbi-section' }, [
			E('h3', {}, [_('Status')]), state, totals, warn, table, plot.node,
			E('div', { 'class': 'cbi-section-actions' }, [
				action(_('Measure baseline'), measure), ' ', action(_('Reset learning'), reset)
			]),
			E('details', {}, [E('summary', {}, [_('Log')]), logs])
		]);
		function update(d) {
			const links = d.links || [];
			const sum = [0, 0];
			const active = links.some(l => l.Share || l.Live6);
			set(state, !d.running ? _('Stopped') : d.error ? _('Error') : d.measuring ? _('Measuring') :
				active ? _('Running') : _('Normal routing'));
			set(warn, capabilityNotes(d));
			buttons.forEach(b => { b.disabled = !d.running || d.measuring || !L.hasViewPermission(); });
			for (const [name, cells] of rows)
				if (!links.some(l => l.Name === name)) { cells[0].parentNode.remove(); rows.delete(name); }
			for (const l of links) {
				let cells = rows.get(l.Name);
				if (!cells) {
					cells = columns.map(c => E('div', { 'class': 'td', 'data-title': c }));
					rows.set(l.Name, cells);
					table.appendChild(E('div', { 'class': 'tr' }, cells));
				}
				const values = [l.Name, [l.Live && 'IPv4', l.Live6 && 'IPv6'].filter(Boolean).join(' + ') || _('Down'),
					rate(l.Rate[0]), rate(l.Rate[1]), l.RTT ? l.RTT.toFixed(1) + ' ms' : '—',
					Math.round(l.Load * 100) + '%', d.counts ? l.Connections : '—',
					size(l.Bytes[0]), size(l.Bytes[1]), l.Capacity.map(rate).join(' / '), (100 * l.Share / 1024).toFixed(1) + '%'];
				values.forEach((v, i) => set(cells[i], v));
				sum[0] += l.Rate[0]; sum[1] += l.Rate[1];
			}
			set(totals, d.running ? _('Download') + ' ' + rate(sum[0]) + ' / ' + _('Upload') + ' ' +
				rate(sum[1]) + ' / CPU ' + d.cpu.toFixed(1) + '% / RSS ' + size(d.rss) : '');
			if (d.time !== last) { last = d.time; plot.update(sum); }
			set(logs, (d.log || []).join('\n'));
		}
		function refresh() {
			if (busy || document.hidden) return Promise.resolve();
			busy = true;
			return status().then(update).catch(e => set(warn, e.message)).finally(() => { busy = false; });
		}
		return m.render().then(node => {
			update(data[2]);
			poll.add(refresh, 2);
			return E('div', {}, [panel, node]);
		});
	},

	handleSaveApply(ev, mode) {
		ui.showIndicator('net-merge-apply', _('Applying settings…'), null, 'active');
		return this.handleSave(ev).then(() => ui.changes.apply(mode == '0'))
			.finally(() => ui.hideIndicator('net-merge-apply'));
	}
});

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
const updateStatus = rpc.declare({ object: 'net-merge', method: 'update_status', reject: true });
const updateCheck = rpc.declare({ object: 'net-merge', method: 'update_check', reject: true });
const updateInstall = rpc.declare({ object: 'net-merge', method: 'update_install', params: ['ticket'], reject: true });
const canCall = rpc.declare({ object: 'session', method: 'access', params: ['scope', 'object', 'function'], expect: { access: false } });
const readUpdate = () => updateStatus().catch(() => null);
const rate = v => (v / 125000).toFixed(2) + ' Mbit/s';
const size = v => (v / 1048576).toFixed(2) + ' MiB';
const names = value => Array.isArray(value) ? value : String(value || '').trim().split(/\s+/).filter(Boolean);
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

function updatePanel(initial, grants) {
	const labels = {
		unknown: _('Not checked yet'), checking: _('Checking GitHub…'), ready: _('Update available'),
		current: _('No newer stable release'), installing: _('Installing update…'),
		installed: _('Update installed. Reload this page to use the new version.'),
		error: _('Update failed')
	};
	const info = E('p', { role: 'status' }), versions = E('p'), last = E('p'), feedback = E('p', { role: 'status' });
	let state = null, pending = false, reading = false, generation = 0;

	function permitted(method) {
		if (!state || !Object.hasOwn(labels, state.phase) || pending ||
		    state.phase === 'checking' || state.phase === 'installing') return false;
		if (method === 'update_check') return grants[0] === true;
		return grants[1] === true && state.phase === 'ready' && typeof state.latest === 'string' &&
			state.latest !== '' && typeof state.ticket === 'string' && state.ticket !== '';
	}
	function buttons() {
		check.disabled = !permitted('update_check');
		install.disabled = !permitted('update_install');
	}
	function draw(value) {
		state = value;
		set(info, state && Object.hasOwn(labels, state.phase) ?
			labels[state.phase] + (state.phase === 'error' && state.error ? ': ' + state.error : '') :
			_('Update status unavailable'));
		set(versions, _('Installed: %s · Latest stable: %s').format(state?.installed || '—', state?.latest || '—'));
		set(last, _('Last checked: %s').format(Number(state?.checked) > 0 ?
			new Date(state.checked * 1000).toLocaleString() : '—'));
		buttons();
	}
	async function refresh() {
		if (reading || pending || document.hidden) return;
		const before = generation;
		reading = true;
		try {
			const value = await readUpdate();
			if (before === generation) draw(value);
		} finally { reading = false; }
	}
	async function run(method) {
		if (!permitted(method)) return;
		const installing = method === 'update_install', offered = state;
		if (installing && !window.confirm(_('Install Net Merge %s now? Routing and access to LuCI may briefly be interrupted.').format(offered.latest))) return;
		generation++;
		pending = true;
		buttons();
		set(feedback, '');
		try {
			const result = await (installing ? updateInstall(offered.ticket) : updateCheck());
			if (result?.ok === true) {
				draw(Object.assign({}, offered, { phase: installing ? 'installing' : 'checking', ticket: '' }));
			} else {
				// Do not leave a stale release actionable, even if the next read fails.
				draw(null);
				set(feedback, result?.error === 'stale' ? _('This offer has changed. Check again before installing.') :
					result?.error === 'busy' ? _('An update operation is already running.') : _('Could not start the update operation.'));
			}
		} catch (e) {
			draw(null);
			set(feedback, _('The router did not confirm the request. Check its status before retrying.'));
		} finally {
			pending = false;
			buttons();
			await refresh();
		}
	}
	const check = E('button', { type: 'button', class: 'btn cbi-button', click: () => run('update_check') }, [_('Check now')]);
	const install = E('button', { type: 'button', class: 'btn cbi-button cbi-button-action', click: () => run('update_install') }, [_('Install update')]);
	draw(initial);
	poll.add(refresh, 5);
	return E('div', { class: 'cbi-section' }, [
		E('h3', {}, [_('Software updates')]), info, versions, last,
		E('p', {}, [_('GitHub is checked every 12 hours. Updates are only installed when you confirm.')]),
		E('div', { class: 'cbi-section-actions' }, [check, ' ', install]), feedback
	]);
}

return view.extend({
	load() {
		return Promise.all([uci.load('net-merge'), network.getNetworks(), status().catch(e => ({ fetch_error: e.message || _('Status unavailable') })),
			readUpdate(), Promise.all(['update_check', 'update_install'].map(method =>
				canCall('ubus', 'net-merge', method).catch(() => false)))]);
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
		const networks = new Map(data[1].filter(n => n.getName() !== 'loopback').map(n => [n.getName(), n]));
		const ifname = n => n?.getL3Device()?.getName() || n?.getIfname();
		const networkLabel = n => [n.getName(), ifname(n), n.isUp() ? _('Interface up') : _('Interface down')]
			.filter((v, i, a) => v && a.indexOf(v) === i).join(' · ');
		const cfg = (id, key) => uci.get('net-merge', id, key);
		const lan = field('basic', form.MultiValue, 'lan', _('Client networks (LAN)'), null, null,
			_('Choose the OpenWrt networks for your clients. LAN ports and Wi-Fi on the same bridge only need one network.'));
		lan.rmempty = false;
		lan.load = id => names(cfg(id, 'lan') || 'lan');
		lan.write = (id, value) => uci.set('net-merge', id, 'lan', names(value).join(' '));
		for (const [name, n] of networks) lan.value(name, networkLabel(n));
		for (const name of lan.load('main')) if (!networks.has(name)) lan.value(name);
		// Cross-field checks must also run on save even if the user never focused the input.
		const checkOnSave = (o, type) => {
			o.parse = function(id) {
				if (this.isActive(id)) {
					const result = this.validate(id, this.formvalue(id));
					if (result !== true) {
						this.getUIElement(id)?.setInvalid?.(result);
						return Promise.reject(new TypeError(result));
					}
				}
				return type.prototype.parse.call(this, id);
			};
		};
		const selectedLAN = () => names(lan.formvalue('main') ?? lan.cfgvalue('main'));
		const sameNetwork = (a, b) => a === b || (ifname(networks.get(a)) &&
			ifname(networks.get(a)) === ifname(networks.get(b)));
		const overlapsLAN = (value, list = selectedLAN()) => value && list.some(n => sameNetwork(value, n));
		lan.validate = (id, value) => {
			const list = names(value);
			if (!list.length) return _('Choose at least one client network.');
			return uci.sections('net-merge', 'uplink').some(uplink => uplink.enabled !== '0' &&
				(overlapsLAN(uplink.network, list) || overlapsLAN(uplink.network6, list))) ?
				_('Client networks and WANs must not use the same network or device.') : true;
		};
		checkOnSave(lan, form.MultiValue);
		const gameClients = field('basic', form.DynamicList, 'game_clients', _('Devices using Game Mode'), null,
			'ip4addr("nomask")', _('Optional: local IPv4 addresses. Leave empty to prioritize eligible UDP from all clients.'));
		gameClients.depends('game', '1');
		gameClients.retain = true;
		gameClients.load = id => names(cfg(id, 'game_clients'));
		gameClients.write = (id, value) => {
			const list = names(value);
			if (list.length > 32) throw new TypeError(_('Enter at most 32 device addresses.'));
			return uci.set('net-merge', id, 'game_clients', list.join(' '));
		};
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
			_('Use the same priority to share new connections. For a backup WAN, use a higher number (e.g. main 1, backup 2). Limits drop packets above the cap; 0 means unlimited.'));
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
		const wan = option(form.ListValue, 'network', _('Upstream network (WAN)'));
		wan.rmempty = false;
		wan.value('', _('Choose a WAN'));
		wan.textvalue = id => cfg(id, 'network') ? '%h'.format(cfg(id, 'network')) : null;
		const wan6 = option(form.ListValue, 'network6', _('IPv6 network'), null, null, true);
		wan6.value('', _('Same network'));
		w.addModalOptions = (section, id) => {
			for (const key of ['network', 'network6']) {
				const input = section.children.find(o => o.option === key);
				// Modal options are clones. Make independent choice arrays for this edit.
				input.keylist = input.keylist.slice();
				input.vallist = input.vallist.slice();
				for (const [name, n] of networks)
					if (!overlapsLAN(name) || name === cfg(id, key)) input.value(name, networkLabel(n));
				const current = cfg(id, key);
				if (current && !networks.has(current)) input.value(current);
			}
		};
		const slot = option(form.Value, 'slot', _('Stable slot'), null, 'range(1,16)', true);
		slot.rmempty = false;
		slot.forcewrite = true;
		slot.load = id => {
			const current = cfg(id, 'slot');
			if (current) return current;
			const used = new Set(w.cfgsections().map(other => Number(cfg(other, 'slot'))));
			for (let i = 1; i <= 16; i++) if (!used.has(i)) return String(i);
			return '';
		};
		slot.validate = (id, value) => w.cfgsections().some(other => other !== id &&
			Number(cfg(other, 'slot')) === Number(value)) ? _('Choose a unique value.') : true;
		wan.validate = (id, value) => {
			if (!value || !networks.has(value)) return _('Choose an existing WAN network.');
			if (overlapsLAN(value)) return _('Client networks and WANs must not use the same network or device.');
			return w.cfgsections().some(other => other !== id && cfg(other, 'network') === value) ?
				_('Choose a unique value.') : true;
		};
		wan6.validate = (id, value) => !value ? true :
			!networks.has(value) ? _('Choose an existing WAN network.') :
			overlapsLAN(value) ? _('Client networks and WANs must not use the same network or device.') : true;
		checkOnSave(wan, form.ListValue);
		checkOnSave(wan6, form.ListValue);
		checkOnSave(slot, form.Value);
		option(form.Value, 'weight', _('Weight'), 1, 'range(1,1000)');
		option(form.Value, 'priority', _('Priority'), 1, 'range(1,255)');
		option(form.Value, 'down', _('Download limit (Mbit/s)'), 0, 'range(0,100000)', true);
		option(form.Value, 'up', _('Upload limit (Mbit/s)'), 0, 'range(0,100000)', true);
		option(form.Flag, 'measure', _('Include in active speed tests'), 1, null, true);
		option(form.Value, 'probe', _('Custom IPv4 probe'), null, 'ip4addrport', true);
		option(form.Value, 'profile', _('Link identity (change when switching providers)'), null, 'uciname', true);

		const state = E('strong', { 'role': 'status' }), totals = E('p'), warn = E('p'), logs = E('pre');
		const lastSeen = E('p'), gameInfo = E('p'), measureInfo = E('p'), actionInfo = E('p', { 'role': 'status' });
		const plot = graph();
		const columns = [_('WAN'), _('Status'), _('Download'), _('Upload'), _('RTT'), _('Load'),
			_('Connections'), _('Received'), _('Sent'), _('Estimated down / up'), _('Planned share of new IPv4 flows')];
		const table = E('div', { 'class': 'table' },
			[E('div', { 'class': 'tr table-titles' }, columns.map(c => E('div', { 'class': 'th' }, [c])))]);
		const rows = new Map();
		let busy = false, pending = false, last = null, plotted = null, current = {};
		const applyButtons = () => {
			const blocked = pending || !current.running || current.error || current.measuring || !L.hasViewPermission();
			measureButton.disabled = !!(blocked || current.measure_ready === false || current.measure_cooldown);
			resetButton.disabled = !!blocked;
		};
		const action = (label, method, confirmation) => E('button', {
			'class': 'btn cbi-button cbi-button-action', type: 'button',
			click: async () => {
				if (pending || (confirmation && !window.confirm(confirmation))) return;
				pending = true;
				set(actionInfo, '');
				applyButtons();
				try {
					await method();
					set(actionInfo, _('Request sent. Check the status and log for the result.'));
					await refresh();
				} catch (e) {
					set(actionInfo, e.message || _('Could not send request.'));
				} finally {
					pending = false;
					applyButtons();
				}
			}
		}, [label]);
		const measureButton = action(_('Measure baseline'), measure);
		const resetButton = action(_('Reset learning'), reset,
			_('Reset learned speed estimates for all WANs? Network settings will be kept.'));
		const panel = E('div', { 'class': 'cbi-section' }, [
			E('h3', {}, [_('Status')]), state, lastSeen, totals, warn,
			E('p', {}, [_('The planned IPv4 share is not measured traffic. IPv6 uses source prefixes.')]), gameInfo,
			table, plot.node,
			E('div', { 'class': 'cbi-section-actions' }, [measureButton, ' ', resetButton]),
			measureInfo, actionInfo,
			E('details', {}, [E('summary', {}, [_('Log')]), logs])
		]);
		function update(d) {
			current = d;
			const links = d.links || [];
			const sum = [0, 0];
			const active = links.some(l => l.Share || l.Live6);
			set(state, d.fetch_error || d.service_state === 'unknown' ? _('Status unavailable') :
				d.service_state === 'disabled' ? _('Disabled in settings') :
				d.service_state === 'starting' ? _('Waiting for first status update') :
				d.service_state === 'stale' ? _('Status update interrupted') :
				!d.running ? _('Stopped') : d.error ? _('Error') : d.measuring ? _('Measuring') :
				active ? _('Running') : _('Normal routing'));
			if (d.time) last = d.time;
			set(lastSeen, last ? _('Last update: %s').format(new Date(last * 1000).toLocaleTimeString()) : '');
			set(warn, d.fetch_error || capabilityNotes(d));
			const gameLink = links.find(l => l.GameShare > 0);
			set(gameInfo, d.running && !d.error && d.game ? (gameLink ?
				_('Game Mode: eligible IPv4 UDP prefers %s.').format(gameLink.Name) :
				_('Game Mode: no preferred WAN.')) : '');
			set(measureInfo, !d.running ? '' : d.measuring ? _('Measuring') :
				d.measure_ready === false ? _('Set a reference server and include a WAN with an IPv4 path to measure.') :
				d.measure_cooldown > 0 ? _('Next measurement in %s s.').format(d.measure_cooldown) :
				d.measure_count > 0 ? _('Up to %s MiB across %s WAN(s), plus protocol overhead.')
					.format(d.measure_count * 16, d.measure_count) :
				_('Up to 16 MiB per measured WAN, plus protocol overhead.'));
			applyButtons();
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
			if (d.running && d.time && d.time !== plotted) { plotted = d.time; plot.update(sum); }
			set(logs, (d.log || []).join('\n'));
		}
		function refresh() {
			if (busy || document.hidden) return Promise.resolve();
			busy = true;
			return status().then(update).catch(e => update({ fetch_error: e.message || _('Status unavailable') }))
				.finally(() => { busy = false; });
		}
		return m.render().then(node => {
			update(data[2]);
			poll.add(refresh, 2);
			return E('div', {}, [panel, updatePanel(data[3], data[4]), node]);
		});
	},

	handleSaveApply(ev, mode) {
		ui.showIndicator('net-merge-apply', _('Applying settings…'), null, 'active');
		return this.handleSave(ev).then(() => ui.changes.apply(mode == '0'))
			.finally(() => ui.hideIndicator('net-merge-apply'));
	}
});

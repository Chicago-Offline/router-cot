// SPDX-License-Identifier: MIT
//
// LuCI view for router-cot.
//
// This form is the only UI for /etc/config/router-cot, which the procd init
// script translates into daemon flags (decision D9 - the daemon has no UCI
// parser). Anything added here needs a matching line in router-cot.init or it
// silently does nothing.
//
// The validators are the point of this file. Two of the three ways to
// misconfigure this daemon produce a service that starts cleanly and then
// behaves wrongly in a way you can only see from an ATAK client:
//
//   * stale <= the worst-case reporting gap -> the marker expires between
//                                              updates and blinks
//   * no interface                          -> an unpinned send leaves by the
//                                              WAN uplink
//
// Catching those at the form is worth more than catching them in syslog.

'use strict';
'require view';
'require form';
'require rpc';
'require network';
'require poll';
'require ui';

var callServiceList = rpc.declare({
	object: 'service',
	method: 'list',
	params: ['name'],
	expect: { '': {} }
});

var callGPSStatus = rpc.declare({
	object: 'router-cot-gps',
	method: 'status',
	reject: true
});

var callSetGPSTime = rpc.declare({
	object: 'router-cot-gps',
	method: 'set_time',
	reject: true
});

function gpsPanel() {
	var content = E('div', {}, _('Loading GPS status...'));
	var notice = E('p');
	var button = E('button', {
		'class': 'btn',
		'type': 'button',
		'disabled': true,
		'click': function() {
			if (!window.confirm(_('Set the router system clock from GPS? This affects all services, and NTP may change it again. GPS time is approximate.')))
				return;
			button.disabled = true;
			callSetGPSTime().then(function(result) {
				notice.textContent = result && result.error ? result.error :
					(result && result.clock_set === true ? _('System clock set from GPS.') :
						_('GPS clock action returned an invalid response.'));
				return refresh();
			}).catch(function(err) {
				notice.textContent = _('Could not set the system clock: ') + String(err);
			});
		}
	}, _('Set router time from GPS'));

	function refresh() {
		return callGPSStatus().then(function(r) {
			if (!r || typeof r !== 'object')
				throw new Error(_('Invalid GPS status response'));
			var lines = [];
			button.disabled = !r.can_set_time;
			if (r.error) {
				lines.push(r.error);
			} else if (r.source === 'static') {
				lines.push(_('GPS inactive: fixed-position mode is selected.'));
			} else if (r.state === 'waiting') {
				lines.push(_('Waiting for recent GPS data.'));
			} else {
				lines.push((r.state === 'locked' ? _('GPS lock') : _('No GPS lock')) +
					(r.mode ? ' (' + r.mode + ')' : ''));
				lines.push(_('Satellites used / in view: ') +
					(r.satellites_used == null ? _('unknown') : r.satellites_used) + ' / ' +
					(r.satellites_in_view == null ? _('unknown') : r.satellites_in_view));
				if (r.latitude != null && r.longitude != null)
					lines.push(_('Position: ') + r.latitude.toFixed(7) + ', ' + r.longitude.toFixed(7));
				if (r.gps_time)
					lines.push(_('GPS time (UTC): ') + r.gps_time);
				if (r.state === 'locked' && !r.publishable)
					lines.push(_('Position is not currently publishable; check router clock skew.'));
			}
			while (content.firstChild) content.removeChild(content.firstChild);
			lines.forEach(function(line) { content.appendChild(E('div', {}, line)); });
		}).catch(function(err) {
			button.disabled = true;
			content.textContent = _('GPS status unavailable: ') + String(err);
		});
	}

	poll.add(refresh, 3);
	refresh();
	return E('div', { 'class': 'cbi-section' }, [
		E('h3', {}, _('GPS status')),
		content,
		E('p', {}, [ button ]),
		notice
	]);
}

// parseGoDuration converts a Go duration string to seconds.
//
// The daemon parses these with time.ParseDuration, so the form has to agree
// with Go's grammar rather than invent its own. Returns null for anything
// Go would reject, which is also what makes this usable as a validator.
function parseGoDuration(v) {
	if (v === null || v === undefined) return null;
	var s = String(v).trim();
	if (s === '') return null;
	if (!/^[0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h)([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))*$/.test(s))
		return null;
	var mult = { ns: 1e-9, us: 1e-6, ms: 1e-3, s: 1, m: 60, h: 3600 };
	var re = /([0-9]+(?:\.[0-9]+)?)(ns|us|ms|s|m|h)/g;
	var total = 0, m;
	while ((m = re.exec(s)) !== null) total += parseFloat(m[1]) * mult[m[2]];
	return total;
}

function durationValidator(value) {
	if (value === '' || value === null) return true;
	return parseGoDuration(value) !== null
		? true
		: _('Expected a Go duration such as 5s, 30s, 2m or 1h30m');
}

function statusBanner(running, enabled) {
	var cls, text;
	if (running) {
		cls = 'success';
		text = _('router-cot is running');
	} else if (enabled) {
		cls = 'warning';
		text = _('router-cot is enabled but not running - check the System Log');
	} else {
		cls = 'warning';
		text = _('router-cot is stopped');
	}
	return E('div', { 'class': 'alert-message ' + cls }, [ E('strong', {}, text) ]);
}

return view.extend({
	load: function() {
		return Promise.all([
			network.getDevices(),
			L.resolveDefault(callServiceList('router-cot'), {})
		]);
	},

	render: function(data) {
		var devices = data[0] || [];
		var svc = (data[1] || {})['router-cot'] || {};
		var inst = (svc.instances || {})['instance1'] || {};
		var running = inst.running === true;

		var m, s, o;

		m = new form.Map('router-cot', _('Router CoT'),
			_('Publish this router\u2019s position to ATAK clients on the local network as a Cursor-on-Target marker.'));

		s = m.section(form.NamedSection, 'main', 'router-cot');
		s.anonymous = true;
		s.addremove = false;

		s.tab('general', _('General'));
		s.tab('position', _('Position'));
		s.tab('reporting', _('Reporting'));
		s.tab('network', _('Network'));
		s.tab('telemetry', _('Router info'));
		s.tab('takserver', _('TAK server'));
		s.tab('identity', _('Identity'));

		/* ---------------- General ---------------- */

		o = s.taboption('general', form.Flag, 'enabled', _('Enabled'),
			_('This service broadcasts the router\u2019s physical position. It ships disabled on purpose.'));
		o.rmempty = false;

		o = s.taboption('general', form.Value, 'callsign', _('Callsign'),
			_('Name shown on the marker in ATAK. Defaults to the router hostname.'));
		o.placeholder = 'CHIOFF-RTR';

		o = s.taboption('general', form.Value, 'type', _('CoT type'),
			_('MIL-STD-2525 style type string. a-f-G-E-S is friendly / ground / equipment / sensor.'));
		o.default = 'a-f-G-E-S';
		o.placeholder = 'a-f-G-E-S';

		o = s.taboption('general', form.Value, 'remarks', _('Remarks'),
			_('Free text carried in the marker detail.'));

		/* ---------------- Position ---------------- */

		o = s.taboption('position', form.ListValue, 'position_source', _('Position source'));
		o.value('gnss', _('GNSS receiver (direct NMEA)'));
		o.value('gpsd', _('GPSD (shared receiver)'));
		o.value('static', _('Fixed coordinates'));
		o.default = 'gnss';
		o.description = _('A fixed position is reported as how=h-e (human entered) rather than m-g (machine, GPS), so clients can tell an asserted position from a measured one.');

		o = s.taboption('position', form.Value, 'gpsd_address', _('GPSD address'),
			_('GPSD TCP address, host:port. Configure and start GPSD separately; it owns the receiver.'));
		o.depends('position_source', 'gpsd');
		o.placeholder = '127.0.0.1:2947';

		o = s.taboption('position', form.Value, 'gpsd_device', _('GPSD device'),
			_('Optional GPSD device path. When empty, the first device reported is used until reconnect.'));
		o.depends('position_source', 'gpsd');
		o.placeholder = '/dev/ttyACM0';

		o = s.taboption('position', form.Value, 'usb_id', _('USB id'),
			_('Select the receiver by USB vendor:product, e.g. 1546:01a7. Preferred over a device path: it survives the receiver moving between /dev/ttyACM0 and /dev/ttyACM1.'));
		o.depends('position_source', 'gnss');
		o.placeholder = '1546:01a7';

		o = s.taboption('position', form.Value, 'usb_serial', _('USB serial'),
			_('Select the receiver by USB iSerial. Use when two identical receivers are attached.'));
		o.depends('position_source', 'gnss');

		o = s.taboption('position', form.Value, 'device', _('Device path'),
			_('Explicit serial device. Leave every selector empty to auto-detect a single attached receiver.'));
		o.depends('position_source', 'gnss');
		o.placeholder = '/dev/ttyACM0';

		o = s.taboption('position', form.Value, 'lat', _('Latitude'),
			_('Decimal degrees, WGS-84.'));
		o.depends('position_source', 'static');
		o.placeholder = '41.9228';
		o.validate = function(section_id, value) {
			if (value === '' || value === null) return _('A fixed position needs both latitude and longitude');
			var n = parseFloat(value);
			if (isNaN(n)) return _('Not a number');
			if (n < -90 || n > 90) return _('Latitude must be between -90 and 90');
			return true;
		};

		o = s.taboption('position', form.Value, 'lon', _('Longitude'),
			_('Decimal degrees, WGS-84.'));
		o.depends('position_source', 'static');
		o.placeholder = '-87.6828';
		o.validate = function(section_id, value) {
			if (value === '' || value === null) return _('A fixed position needs both latitude and longitude');
			var n = parseFloat(value);
			if (isNaN(n)) return _('Not a number');
			if (n < -180 || n > 180) return _('Longitude must be between -180 and 180');
			// Null Island. Almost always an unset field rather than a real
			// coordinate, and the daemon refuses it too.
			var latOpt = this.map.lookupOption('lat', section_id);
			var lat = latOpt ? parseFloat(latOpt[0].formvalue(section_id)) : NaN;
			if (lat === 0 && n === 0)
				return _('0,0 is Null Island - that is almost always an unset value, not a position');
			return true;
		};

		o = s.taboption('position', form.Value, 'hae', _('Altitude (HAE)'),
			_('Height above the WGS-84 ellipsoid, in metres. Optional: leave empty and the marker carries no altitude rather than a guessed one.'));
		o.depends('position_source', 'static');
		o.datatype = 'float';

		/* ---------------- Reporting ---------------- */

		o = s.taboption('reporting', form.ListValue, 'strategy', _('Strategy'));
		o.value('interval', _('Fixed interval'));
		o.value('adaptive', _('On change (movement, turn, heartbeat)'));
		o.value('power-cycle', _('USB power saving (GL-MT3000 only)'));
		o.default = 'interval';
		o.description = _('USB power saving turns off the entire USB controller between GPS acquisitions, disconnecting every USB device. Use only on a GL-MT3000 with a USB GPS; it is not suitable for USB storage, modems, or other devices.');
		o.validate = function(section_id, value) {
			var source = this.map.lookupOption('position_source', section_id);
			if (value === 'power-cycle' && source && source[0].formvalue(section_id) === 'static')
				return _('USB power saving requires a USB GPS, not a fixed position.');
			if (value === 'power-cycle' && source && source[0].formvalue(section_id) === 'gpsd')
				return _('USB power saving cannot be used with a shared GPSD receiver.');
			return true;
		};

		o = s.taboption('reporting', form.Value, 'interval', _('Reporting interval'),
			_('Transmit period in fixed-interval mode; a floor on the transmit rate in on-change mode; or USB-off time after each power-saving attempt. Go duration syntax: 5s, 30s, 2m.'));
		o.default = '5s';
		o.placeholder = '5s';
		o.validate = function(section_id, value) { return durationValidator(value); };

		o = s.taboption('reporting', form.Value, 'acquire_timeout', _('GPS acquisition timeout'),
			_('Maximum time to acquire and publish a fresh fix before switching USB off and retrying after the reporting interval.'));
		o.depends('strategy', 'power-cycle');
		o.default = '2m';
		o.placeholder = '2m';
		o.validate = function(section_id, value) { return durationValidator(value); };

		o = s.taboption('reporting', form.Value, 'max_interval', _('Heartbeat interval'),
			_('Transmit at least this often even when nothing has changed, so the marker does not go stale while the router is parked.'));
		o.depends('strategy', 'adaptive');
		o.default = '1m';
		o.placeholder = '1m';
		o.validate = function(section_id, value) {
			var base = durationValidator(value);
			if (base !== true) return base;
			var ivOpt = this.map.lookupOption('interval', section_id);
			var iv = ivOpt ? parseGoDuration(ivOpt[0].formvalue(section_id) || '5s') : null;
			var mx = parseGoDuration(value);
			if (iv !== null && mx !== null && mx <= iv)
				return _('The heartbeat must be longer than the reporting interval.');
			return true;
		};

		o = s.taboption('reporting', form.Value, 'move_threshold', _('Movement threshold (m)'),
			_('Metres from the last transmitted position that trigger a report. 0 disables the movement trigger. Below about 10 m you are inside the scatter of a consumer receiver standing still, so a parked router will report continuously.'));
		o.depends('strategy', 'adaptive');
		o.default = '25';
		o.placeholder = '25';
		o.datatype = 'ufloat';

		o = s.taboption('reporting', form.Value, 'turn_threshold', _('Turn threshold (deg)'),
			_('Course change that triggers a report. 0 disables the turn trigger.'));
		o.depends('strategy', 'adaptive');
		o.default = '45';
		o.placeholder = '45';
		o.datatype = 'range(0,180)';

		o = s.taboption('reporting', form.Value, 'min_speed', _('Minimum speed (m/s)'),
			_('Ignore course changes below this ground speed. A stationary receiver reports a course that spins through 360 degrees, and without a floor that noise alone fires the turn trigger.'));
		o.depends('strategy', 'adaptive');
		o.default = '1.0';
		o.placeholder = '1.0';
		o.datatype = 'ufloat';

		o = s.taboption('reporting', form.Value, 'min_sats', _('Minimum satellites'),
			_('Do not believe movement reported on fewer satellites than this. 0 disables the check. A weak solution wanders tens of metres and reports ground speed on a router that is bolted down, so without this a parked node reports continuously. It still transmits on the heartbeat.'));
		o.depends('strategy', 'adaptive');
		o.default = '5';
		o.placeholder = '5';
		o.datatype = 'range(0,32)';

		o = s.taboption('reporting', form.Flag, 'require_3d', _('Require a 3D fix for movement'),
			_('Ignore movement reported by a 2D solution. 2D means no height component and is the usual symptom of poor geometry. Affects the movement triggers only, never whether the position is transmitted.'));
		o.depends('strategy', 'adaptive');
		o.default = '1';
		o.rmempty = false;

		o = s.taboption('reporting', form.Value, 'stale', _('Stale after'),
			_('How long a client keeps the marker after the event time. Must be longer than the longest gap between transmissions.'));
		o.default = '5m';
		o.placeholder = '5m';
		o.validate = function(section_id, value) {
			var base = durationValidator(value);
			if (base !== true) return base;
			// The gap that matters is the worst case, which in on-change
			// mode is the heartbeat, not the floor. Checking against the
			// interval here would wave through a config that reports every
			// 5 s while moving, goes quiet for ten minutes when parked, and
			// expires from every client in between.
			var stratOpt = this.map.lookupOption('strategy', section_id);
			var strat = stratOpt ? stratOpt[0].formvalue(section_id) : 'interval';
			var gapName = (strat === 'adaptive') ? 'max_interval' : 'interval';
			var gapDef = (strat === 'adaptive') ? '1m' : '5s';
			var gapOpt = this.map.lookupOption(gapName, section_id);
			var gap = gapOpt ? parseGoDuration(gapOpt[0].formvalue(section_id) || gapDef) : null;
			if (strat === 'power-cycle') {
				var timeoutOpt = this.map.lookupOption('acquire_timeout', section_id);
				var timeout = timeoutOpt ? parseGoDuration(timeoutOpt[0].formvalue(section_id) || '2m') : null;
				gap = gap !== null && timeout !== null ? gap + timeout : null;
			}
			var st = parseGoDuration(value);
			if (gap !== null && st !== null && st <= gap)
				return (strat === 'adaptive')
					? _('Stale must be longer than the heartbeat interval, or the marker expires between updates and blinks on and off in ATAK.')
					: (strat === 'power-cycle')
					? _('Stale must be longer than the reporting interval plus the GPS acquisition timeout.')
					: _('Stale must be longer than the reporting interval, or the marker expires between updates and blinks on and off in ATAK.');
			return true;
		};

		o = s.taboption('reporting', form.Value, 'max_age', _('Maximum clock skew'),
			_('Reject a fix whose receiver time disagrees with the router clock by more than this. A router with no RTC boots in 1970, and a marker stamped 1970 arrives permanently stale.'));
		o.default = '1m';
		o.placeholder = '1m';
		o.validate = function(section_id, value) { return durationValidator(value); };

		/* ---------------- Network ---------------- */

		o = s.taboption('network', form.DynamicList, 'interface', _('Egress interface'),
			_('Interfaces to transmit on. Required: there is deliberately no default, because an unpinned multicast send leaves by the default route, which on a travel router is the WAN uplink.'));
		devices.forEach(function(dev) {
			var n = dev.getName();
			if (n && n !== 'lo') o.value(n);
		});
		o.validate = function(section_id, value) {
			var autoOpt = this.map.lookupOption('auto_interfaces', section_id);
			var auto = autoOpt ? autoOpt[0].formvalue(section_id) : '0';
			// LuCI validates a DynamicList one entry at a time, and that
			// includes the empty "add another" box. `value` therefore says
			// nothing about whether the list is empty: judged on it alone,
			// a configured br-lan was reported as "no interface" and the
			// whole form refused to save. Ask the widget for the list.
			var list = L.toArray(this.formvalue(section_id)).filter(function(v) { return v !== ''; });
			var adding = (value !== null && value !== undefined && value !== '');
			if (list.length === 0 && !adding && auto !== '1')
				return _('Pick at least one interface, or enable automatic selection.');
			return true;
		};

		o = s.taboption('network', form.Value, 'group', _('Multicast group'));
		o.default = '239.2.3.1';
		o.placeholder = '239.2.3.1';
		o.datatype = 'ip4addr';

		o = s.taboption('network', form.Value, 'port', _('Port'));
		o.default = '6969';
		o.placeholder = '6969';
		o.datatype = 'port';

		o = s.taboption('network', form.Value, 'ttl', _('Multicast TTL'),
			_('1 keeps traffic on the local link.'));
		o.default = '1';
		o.datatype = 'range(1,255)';

		o = s.taboption('network', form.DynamicList, 'unicast', _('Extra unicast destinations'),
			_('host:port targets for clients multicast cannot reach, for example across a VPN or a bridge that drops group traffic.'));
		o.placeholder = '10.73.0.245:6969';

		o = s.taboption('network', form.Flag, 'auto_interfaces', _('Automatic interface selection'),
			_('Fan out over every eligible interface. This INCLUDES THE WAN uplink and will send your position upstream unless every uplink is excluded below.'));

		o = s.taboption('network', form.DynamicList, 'exclude_interface', _('Exclude from automatic selection'));
		o.depends('auto_interfaces', '1');
		devices.forEach(function(dev) {
			var n = dev.getName();
			if (n && n !== 'lo') o.value(n);
		});

		o = s.taboption('network', form.Flag, 'loopback', _('Multicast loopback'),
			_('Let listeners running on this router see our own traffic. Off in normal use.'));

		/* ---------------- Router info ---------------- */

		// MultiValue extends DynamicList, so this is stored as a UCI list,
		// which the init script's _multi helper turns into -telemetry flags.
		o = s.taboption('telemetry', form.MultiValue, 'telemetry', _('Include in each event'),
			_('Router stats added to every event: a summary in the marker remarks, which every TAK client shows, and a machine-readable element for plugins and dashboards. Nothing is sent unless selected. Everything selected goes to every recipient of the event, including the TAK server if one is configured, and the two address fields describe your network rather than just this node. A value that cannot be read is left out, never sent as zero.'));
		o.value('uptime', _('Uptime'));
		o.value('load', _('Load average'));
		o.value('memory', _('Memory used (%)'));
		o.value('temperature', _('Temperature (hottest thermal zone)'));
		o.value('clients', _('Wi-Fi client count (this router\u2019s APs)'));
		o.value('uplink', _('Uplink interface and Wi-Fi signal'));
		o.value('traffic', _('Byte counters (egress interfaces and uplink)'));
		o.value('lan_ip', _('LAN address (each egress interface)'));
		o.value('wan_ip', _('Uplink address (as assigned upstream; not a public address behind NAT)'));
		o.optional = true;

		/* ---------------- TAK server ---------------- */

		o = s.taboption('takserver', form.Value, 'tak_server', _('Server'),
			_('host:port of a TAK server to stream events to, in addition to the local network. Leave empty to disable. This is the one destination that is meant to leave the local network: the connection is routed normally, which on a travel router means the WAN uplink. Only the latest event is held while the link is down; nothing is queued or replayed.'));
		o.placeholder = 'takserver.example.com:8089';
		o.validate = function(section_id, value) {
			if (value === '' || value === null) return true;
			if (!/^(\[[0-9a-fA-F:]+\]|[^\s:\[\]]+):([0-9]{1,5})$/.test(value))
				return _('Expected host:port, for example takserver.example.com:8089');
			var port = parseInt(value.replace(/^.*:/, ''), 10);
			if (port < 1 || port > 65535) return _('Port out of range');
			return true;
		};

		o = s.taboption('takserver', form.ListValue, 'tak_protocol', _('Transport'));
		o.value('tls', _('TLS with client certificate (port 8089 style)'));
		o.value('tcp', _('Plain TCP, no encryption or authentication (port 8087 style)'));
		o.default = 'tls';
		o.depends({ 'tak_server': /./ });
		o.description = _('Plain TCP sends the position in cleartext and cannot tell whether it reached the right server. Use it on a trusted network or for a bench test only.');

		o = s.taboption('takserver', form.FileUpload, 'tak_p12', _('Client certificate (.p12)'),
			_('The PKCS#12 bundle the TAK server issued for this node. Uploaded files are kept in /etc/router-cot, which survives sysupgrade.'));
		o.root_directory = '/etc/router-cot';
		o.enable_remove = false;
		o.depends('tak_protocol', 'tls');
		o.validate = function(section_id, value) {
			var certOpt = this.map.lookupOption('tak_cert', section_id);
			var cert = certOpt ? certOpt[0].formvalue(section_id) : '';
			if (value && cert)
				return _('Give either a .p12 bundle or a PEM certificate and key, not both.');
			return true;
		};

		o = s.taboption('takserver', form.Value, 'tak_p12_password', _('.p12 password'),
			_('Stored in /etc/config/router-cot and handed to the daemon through its environment, not its command line. TAK\u2019s conventional default is atakatak.'));
		o.password = true;
		o.depends('tak_protocol', 'tls');

		o = s.taboption('takserver', form.Value, 'tak_cert', _('PEM certificate (alternative to .p12)'),
			_('Path to a PEM client certificate. Needs the key below. Leave empty when using a .p12.'));
		o.placeholder = '/etc/router-cot/client.pem';
		o.depends('tak_protocol', 'tls');
		o.validate = function(section_id, value) {
			var keyOpt = this.map.lookupOption('tak_key', section_id);
			var key = keyOpt ? keyOpt[0].formvalue(section_id) : '';
			if ((value && !key) || (!value && key))
				return _('A PEM identity needs both the certificate and the key.');
			return true;
		};

		o = s.taboption('takserver', form.Value, 'tak_key', _('PEM private key'));
		o.placeholder = '/etc/router-cot/client.key';
		o.depends('tak_protocol', 'tls');

		o = s.taboption('takserver', form.FileUpload, 'tak_truststore', _('Server trust store (.p12)'),
			_('The server\u2019s truststore-root.p12. Optional if the client .p12 already carries the CA chain, which an enrolment bundle usually does. A TAK server\u2019s private CA is not in the system roots.'));
		o.root_directory = '/etc/router-cot';
		o.enable_remove = false;
		o.depends('tak_protocol', 'tls');

		o = s.taboption('takserver', form.Value, 'tak_truststore_password', _('Trust store password'),
			_('Leave empty to reuse the .p12 password.'));
		o.password = true;
		o.depends({ 'tak_protocol': 'tls', 'tak_truststore': /./ });

		o = s.taboption('takserver', form.FileUpload, 'tak_ca', _('CA bundle (PEM, alternative to trust store)'),
			_('A PEM CA file. Takes precedence over the trust store when both are set. Convert a trust store with: openssl pkcs12 -in truststore-root.p12 -nokeys -out ca.pem'));
		o.root_directory = '/etc/router-cot';
		o.enable_remove = false;
		o.depends('tak_protocol', 'tls');

		o = s.taboption('takserver', form.ListValue, 'tak_verify', _('Server certificate check'));
		o.value('full', _('Full: trusted CA and matching hostname'));
		o.value('chain', _('Chain only: trusted CA, hostname ignored'));
		o.value('none', _('None: do not authenticate the server'));
		o.default = 'full';
		o.depends('tak_protocol', 'tls');
		o.description = _('TAK servers are routinely issued certificates whose name does not match the address clients dial; \u201cchain only\u201d is the usual fix and still rejects anything the trusted CA did not issue as a server certificate. \u201cNone\u201d lets anyone on the path read or alter the stream and is for bench work only.');

		/* ---------------- Identity ---------------- */

		o = s.taboption('identity', form.Value, 'uid_file', _('UID file'),
			_('File holding this node\u2019s persistent CoT identity. Changing it makes every client draw a new marker and hold the old one until it goes stale.'));
		o.default = '/etc/router-cot/uid';
		o.placeholder = '/etc/router-cot/uid';

		o = s.taboption('identity', form.Value, 'how', _('CoT how'),
			_('Provenance of the position. Left empty the daemon picks m-g for a receiver and h-e for fixed coordinates, which is almost always what you want.'));
		o.placeholder = _('automatic');

		return m.render().then(function(rendered) {
			return E([], [ statusBanner(running, false), gpsPanel(), rendered ]);
		});
	}
});

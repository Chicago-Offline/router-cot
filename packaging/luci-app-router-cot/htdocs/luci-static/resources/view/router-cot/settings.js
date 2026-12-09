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
		o.value('gnss', _('GNSS receiver'));
		o.value('static', _('Fixed coordinates'));
		o.default = 'gnss';
		o.description = _('A fixed position is reported as how=h-e (human entered) rather than h-e\u2019s GPS counterpart, so clients can tell an asserted position from a measured one.');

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
		o.default = 'interval';
		o.description = _('Fixed interval transmits on a timer whether or not anything changed. On change transmits when the router has travelled far enough or turned sharply enough, with a heartbeat so the marker never expires. With a fixed position nothing ever moves, so on-change reduces to the heartbeat.');

		o = s.taboption('reporting', form.Value, 'interval', _('Reporting interval'),
			_('Transmit period in fixed-interval mode; a floor on the transmit rate in on-change mode. Go duration syntax: 5s, 30s, 2m.'));
		o.default = '5s';
		o.placeholder = '5s';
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
			var st = parseGoDuration(value);
			if (gap !== null && st !== null && st <= gap)
				return (strat === 'adaptive')
					? _('Stale must be longer than the heartbeat interval, or the marker expires between updates and blinks on and off in ATAK.')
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
			var empty = (value === null || value === '' ||
				(Array.isArray(value) && value.filter(function(v) { return v !== ''; }).length === 0));
			if (empty && auto !== '1')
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

		/* ---------------- Identity ---------------- */

		o = s.taboption('identity', form.Value, 'uid_file', _('UID file'),
			_('File holding this node\u2019s persistent CoT identity. Changing it makes every client draw a new marker and hold the old one until it goes stale.'));
		o.default = '/etc/router-cot/uid';
		o.placeholder = '/etc/router-cot/uid';

		o = s.taboption('identity', form.Value, 'how', _('CoT how'),
			_('Provenance of the position. Left empty the daemon picks m-g for a receiver and h-e for fixed coordinates, which is almost always what you want.'));
		o.placeholder = _('automatic');

		return m.render().then(function(rendered) {
			return E([], [ statusBanner(running, false), rendered ]);
		});
	}
});

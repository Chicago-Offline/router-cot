package cot

import (
	"math"
	"strconv"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/telemetry"
)

// RouterSchema is the version of the <__routercot> element. Bump it when an
// attribute changes meaning, not when one is added.
const RouterSchema = "1"

// Router is the <__routercot> detail element: opt-in router state for
// machines to read (D12 in docs/research.md).
//
// Stock ATAK does not display it. It keeps unhandled detail elements as
// opaque data and re-emits them, and a TAK server forwards them, so the
// element survives for a plugin or dashboard. The human-readable copy is in
// remarks, which every TAK client does display.
//
// Attributes are strings on purpose. They are all optional, and several have
// a legitimate zero (an idle load average, no Wi-Fi clients), so a numeric
// type with omitempty would drop real readings. An empty string here means
// exactly one thing: not reported.
type Router struct {
	V           string `xml:"v,attr"`
	UptimeS     string `xml:"uptime_s,attr,omitempty"`
	Load1       string `xml:"load1,attr,omitempty"`
	Load5       string `xml:"load5,attr,omitempty"`
	Load15      string `xml:"load15,attr,omitempty"`
	MemUsedPct  string `xml:"mem_used_pct,attr,omitempty"`
	TempC       string `xml:"temp_c,attr,omitempty"`
	WifiClients string `xml:"wifi_clients,attr,omitempty"`

	LAN    []RouterIface `xml:"lan,omitempty"`
	Uplink *RouterIface  `xml:"uplink,omitempty"`
}

// RouterIface describes one interface inside <__routercot>.
type RouterIface struct {
	Dev     string `xml:"dev,attr"`
	IP      string `xml:"ip,attr,omitempty"`
	RSSIdBm string `xml:"rssi_dbm,attr,omitempty"`
	RxBytes string `xml:"rx_bytes,attr,omitempty"`
	TxBytes string `xml:"tx_bytes,attr,omitempty"`
}

// AttachTelemetry adds a telemetry sample to the event: the structured
// element, and a summary appended to whatever remarks the operator set.
//
// Only valid readings are written. An empty sample changes nothing, so an
// event never carries a bare <__routercot/> that claims telemetry it lacks.
func (e *Event) AttachTelemetry(s telemetry.Snapshot) {
	if s.Empty() {
		return
	}
	if e.Detail == nil {
		e.Detail = &Detail{}
	}

	r := &Router{V: RouterSchema}
	if s.UptimeValid {
		r.UptimeS = strconv.FormatInt(int64(s.Uptime/time.Second), 10)
	}
	if s.LoadValid {
		r.Load1 = decimal(s.Load1, 2)
		r.Load5 = decimal(s.Load5, 2)
		r.Load15 = decimal(s.Load15, 2)
	}
	if s.MemValid {
		r.MemUsedPct = decimal(s.MemUsedPct, 1)
	}
	if s.TempValid {
		r.TempC = decimal(s.TempC, 1)
	}
	if s.WifiClientsValid {
		r.WifiClients = strconv.Itoa(s.WifiClients)
	}
	for _, l := range s.LAN {
		r.LAN = append(r.LAN, routerIface(l))
	}
	if s.Uplink != nil {
		u := routerIface(*s.Uplink)
		r.Uplink = &u
	}
	e.Detail.Router = r

	if e.Detail.Remarks != "" {
		e.Detail.Remarks += "\n"
	}
	e.Detail.Remarks += s.Summary()
}

func routerIface(i telemetry.Iface) RouterIface {
	out := RouterIface{Dev: i.Name, IP: i.IP}
	if i.RSSIValid {
		out.RSSIdBm = strconv.Itoa(i.RSSI)
	}
	if i.TrafficValid {
		out.RxBytes = strconv.FormatUint(i.RxBytes, 10)
		out.TxBytes = strconv.FormatUint(i.TxBytes, 10)
	}
	return out
}

// decimal renders v as a plain decimal with exactly places digits, for the
// same reason Num exists: no exponents on the wire (D8).
func decimal(v float64, places int) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return ""
	}
	return strconv.FormatFloat(v, 'f', places, 64)
}

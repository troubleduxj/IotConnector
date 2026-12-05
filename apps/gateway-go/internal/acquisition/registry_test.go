package acquisition

import (
	"reflect"
	"testing"
)

func TestFactoryRoutesAllProtocolsToGoByDefault(t *testing.T) {
	t.Setenv("FB_DRIVER_MODE", "")
	t.Setenv("GATEWAY_GO_DRIVER_MODE", "")
	factory := NewFactory()
	cases := []struct {
		protocol string
		wantType string
	}{
		{"Modbus TCP", "*acquisition.modbusDriver"},
		{"Siemens Profinet", "*acquisition.s7Driver"},
		{"Mitsubishi MELSEC", "*acquisition.melsecDriver"},
		{"Omron FINS", "*acquisition.finsDriver"},
		{"EtherNet/IP (Rockwell)", "*acquisition.enipDriver"},
		{"SNMP", "*acquisition.snmpDriver"},
		{"OPC UA", "*acquisition.opcuaDriver"},
		{"BACnet/IP", "*acquisition.bacnetDriver"},
		{"MQTT / Sparkplug B", "*acquisition.mqttDriver"},
		{"IEC 60870-5-104", "*acquisition.iec104Driver"},
	}
	for _, tc := range cases {
		driver := factory(Channel{Protocol: tc.protocol, Params: map[string]any{}}, nil, func(Sample) {}, func(ChannelStatus) {})
		if driver == nil {
			t.Fatalf("%s did not route to native Go driver by default", tc.protocol)
		}
		if got := reflect.TypeOf(driver).String(); got != tc.wantType {
			t.Fatalf("%s routed to %s, want %s", tc.protocol, got, tc.wantType)
		}
	}
}

func TestFactoryExplicitDriverSelection(t *testing.T) {
	factory := NewFactory()
	sim := factory(Channel{Protocol: "Modbus TCP", Params: map[string]any{"driver": "simulation"}}, nil, func(Sample) {}, func(ChannelStatus) {})
	if got := reflect.TypeOf(sim).String(); got != "*acquisition.simulationDriver" {
		t.Fatalf("simulation driver routed to %s", got)
	}
	explicit := factory(Channel{Protocol: "BACnet/IP", Params: map[string]any{"driver": "bacnet-go"}}, nil, func(Sample) {}, func(ChannelStatus) {})
	if got := reflect.TypeOf(explicit).String(); got != "*acquisition.bacnetDriver" {
		t.Fatalf("explicit Go driver routed to %s", got)
	}
	if unknown := factory(Channel{Protocol: "BACnet/IP", Params: map[string]any{"driver": "unknown-driver"}}, nil, func(Sample) {}, func(ChannelStatus) {}); unknown != nil {
		t.Fatalf("unknown driver should return nil, got %T", unknown)
	}
}

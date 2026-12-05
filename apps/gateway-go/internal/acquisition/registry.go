package acquisition

// NewFactory returns the protocol registry. All 10 supported industrial protocols
// route to their native Go drivers by default; set params.driver="simulation" to
// use the built-in simulation driver for local testing.
func NewFactory() DriverFactory {
	return func(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
		requested, _ := channel.Params["driver"].(string)
		if requested == "simulation" {
			return newSimulationDriver(channel, tags, publish, setStatus)
		}
		if requested == "" || requested == "auto" || requested == "go" {
			switch channel.Protocol {
			case "Modbus TCP":
				requested = "modbus-go"
			case "Siemens Profinet":
				requested = "s7-go"
			case "Mitsubishi MELSEC":
				requested = "melsec-go"
			case "Omron FINS":
				requested = "fins-go"
			case "EtherNet/IP (Rockwell)":
				requested = "enip-go"
			case "SNMP":
				requested = "snmp-go"
			case "OPC UA":
				requested = "opcua-go"
			case "BACnet/IP":
				requested = "bacnet-go"
			case "MQTT / Sparkplug B":
				requested = "mqtt-go"
			case "IEC 60870-5-104":
				requested = "iec104-go"
			case ProtocolSQLRDB:
				requested = "rdb-go"
			case ProtocolHTTPREST:
				requested = "http-go"
			}
		}
		if requested == "modbus-go" && channel.Protocol == "Modbus TCP" {
			return newModbusDriver(channel, tags, publish, setStatus)
		}
		if requested == "melsec-go" && channel.Protocol == "Mitsubishi MELSEC" {
			return newMelsecDriver(channel, tags, publish, setStatus)
		}
		if requested == "fins-go" && channel.Protocol == "Omron FINS" {
			return newFinsDriver(channel, tags, publish, setStatus)
		}
		if requested == "enip-go" && channel.Protocol == "EtherNet/IP (Rockwell)" {
			return newEnipDriver(channel, tags, publish, setStatus)
		}
		if requested == "snmp-go" && channel.Protocol == "SNMP" {
			return newSNMPDriver(channel, tags, publish, setStatus)
		}
		if requested == "opcua-go" && channel.Protocol == "OPC UA" {
			return newOPCUADriver(channel, tags, publish, setStatus)
		}
		if requested == "bacnet-go" && channel.Protocol == "BACnet/IP" {
			return newBACnetDriver(channel, tags, publish, setStatus)
		}
		if requested == "mqtt-go" && channel.Protocol == "MQTT / Sparkplug B" {
			return newMQTTDriver(channel, tags, publish, setStatus)
		}
		if requested == "iec104-go" && channel.Protocol == "IEC 60870-5-104" {
			return newIEC104Driver(channel, tags, publish, setStatus)
		}
		if requested == "s7-go" && channel.Protocol == "Siemens Profinet" {
			return newS7Driver(channel, tags, publish, setStatus)
		}
		if requested == "rdb-go" && channel.Protocol == ProtocolSQLRDB {
			return newRDBDriver(channel, tags, publish, setStatus)
		}
		if requested == "http-go" && channel.Protocol == ProtocolHTTPREST {
			return newHTTPDriver(channel, tags, publish, setStatus)
		}
		return nil
	}
}

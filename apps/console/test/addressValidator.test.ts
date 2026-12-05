import { describe, expect, it } from 'vitest';
import { addressHint, validateAddress } from '../src/shared/addressValidator';
import { PROTOCOL_CONFIGS } from '../src/shared/protocolConfig';
import { getParamSchema, validateChannelParams } from '../src/shared/paramSchemas';
import type { Protocol } from '../src/shared/types';

describe('validateAddress', () => {
  it('PROTOCOL_CONFIGS 中所有协议的 sampleAddress 均通过校验且均有提示文案', () => {
    for (const [proto, meta] of Object.entries(PROTOCOL_CONFIGS) as [Protocol, (typeof PROTOCOL_CONFIGS)[Protocol]][]) {
      const res = validateAddress(proto, meta.sampleAddress);
      expect(res.ok, `${proto} sampleAddress "${meta.sampleAddress}" failed: ${res.error ?? ''}`).toBe(true);
      expect(addressHint(proto)).toBeTruthy();
      expect(getParamSchema(proto).length, `${proto} missing param schema`).toBeGreaterThan(0);
    }
  });

  it('Modbus TCP 支持 5/6 位 0/1/3/4 地址并拒绝 2xxxx 与非法地址', () => {
    expect(validateAddress('Modbus TCP', '00001').ok).toBe(true);
    expect(validateAddress('Modbus TCP', '10001').ok).toBe(true);
    expect(validateAddress('Modbus TCP', '30011').ok).toBe(true);
    expect(validateAddress('Modbus TCP', '40001').ok).toBe(true);
    expect(validateAddress('Modbus TCP', '400001').ok).toBe(true);
    expect(validateAddress('Modbus TCP', '20001').ok).toBe(false);
    expect(validateAddress('Modbus TCP', '4000').ok).toBe(false);
    expect(validateAddress('Modbus TCP', '50001').ok).toBe(false);
    expect(validateAddress('Modbus TCP', '').ok).toBe(false);
  });

  it('S7 支持 DB 块与 MW/IW/Q 区域地址并校验位语法', () => {
    expect(validateAddress('Siemens Profinet', 'DB301.Real10').ok).toBe(true);
    expect(validateAddress('Siemens Profinet', 'DB301.DBX20.0').ok).toBe(true);
    expect(validateAddress('Siemens Profinet', 'MW0').ok).toBe(true);
    expect(validateAddress('Siemens Profinet', 'IW12').ok).toBe(true);
    expect(validateAddress('Siemens Profinet', 'Q0.3').ok).toBe(true);
    expect(validateAddress('Siemens Profinet', 'DB301.DBX20').ok).toBe(false);
    expect(validateAddress('Siemens Profinet', 'DB301.Real10.1').ok).toBe(false);
  });

  it('MELSEC 支持十进制与十六进制软元件', () => {
    expect(validateAddress('Mitsubishi MELSEC', 'D100').ok).toBe(true);
    expect(validateAddress('Mitsubishi MELSEC', 'ZR1024').ok).toBe(true);
    expect(validateAddress('Mitsubishi MELSEC', 'X1A').ok).toBe(true);
    expect(validateAddress('Mitsubishi MELSEC', 'W1F').ok).toBe(true);
    expect(validateAddress('Mitsubishi MELSEC', 'DB100').ok).toBe(false);
  });

  it('FINS 支持 D/DM/W/CIO/H 位地址并限制位号 0..15', () => {
    expect(validateAddress('Omron FINS', 'D100').ok).toBe(true);
    expect(validateAddress('Omron FINS', 'DM100').ok).toBe(true);
    expect(validateAddress('Omron FINS', 'D100.1').ok).toBe(true);
    expect(validateAddress('Omron FINS', 'CIO0.15').ok).toBe(true);
    expect(validateAddress('Omron FINS', 'D100.16').ok).toBe(false);
  });

  it('EtherNet/IP 支持结构体、数组、Program 作用域与 SLC 地址', () => {
    expect(validateAddress('EtherNet/IP (Rockwell)', 'Motor_Speed').ok).toBe(true);
    expect(validateAddress('EtherNet/IP (Rockwell)', 'Line1.Speed[2].Val').ok).toBe(true);
    expect(validateAddress('EtherNet/IP (Rockwell)', 'Program:MainProgram.MotorSpeed').ok).toBe(true);
    expect(validateAddress('EtherNet/IP (Rockwell)', 'N7:0').ok).toBe(true);
    expect(validateAddress('EtherNet/IP (Rockwell)', 'bad tag name').ok).toBe(false);
  });

  it('OPC UA 校验 NodeId 格式', () => {
    expect(validateAddress('OPC UA', 'ns=2;s=Pressure_Sensor_01').ok).toBe(true);
    expect(validateAddress('OPC UA', 'ns=1;i=2258').ok).toBe(true);
    expect(validateAddress('OPC UA', 'i=2258').ok).toBe(true);
    expect(validateAddress('OPC UA', 's=Device.Temp').ok).toBe(true);
    expect(validateAddress('OPC UA', ' Pressure_Sensor').ok).toBe(false);
  });

  it('validateChannelParams 允许已保存密码字段留空并校验范围', () => {
    expect(validateChannelParams('SNMP', { snmpVersion: '2c', community: '', communitySet: true }).ok).toBe(true);
    expect(validateChannelParams('SNMP', { snmpVersion: '2c', community: '' }).ok).toBe(false);
    expect(validateChannelParams('EtherNet/IP (Rockwell)', { slot: 99 }).ok).toBe(false);
    expect(validateChannelParams('Mitsubishi MELSEC', { byteOrder: 'little' }).ok).toBe(true);
    expect(validateChannelParams('SQL / RDB', { dbEngine: 'sqlite', queryMode: 'latest_row', filePath: '/data/aoi.db' }).ok).toBe(true);
    expect(validateChannelParams('SQL / RDB', { dbEngine: 'oracle', queryMode: 'latest_row', database: 'XEPDB1', sslMode: 'verify-full', tlsCaPath: '/etc/ca.pem', writeEnabled: true }).ok).toBe(true);
    expect(validateChannelParams('SQL / RDB', { dbEngine: 'mysql', queryMode: 'incremental', batchSize: 999 }).ok).toBe(false);
    expect(validateChannelParams('HTTP / REST API', { mode: 'poll', responseFormat: 'json', recordsPath: '$.items', cursorPath: '$.nextCursor', maxPages: 5, writeEnabled: true, writeMethod: 'PUT' }).ok).toBe(true);
    expect(validateChannelParams('HTTP / REST API', { mode: 'poll', responseFormat: 'json', maxPages: 99 }).ok).toBe(false);
    expect(validateChannelParams('OPC UA', { endpointUrl: 'opc.tcp://127.0.0.1:4840', acquisitionMode: 'subscription', publishInterval: 250, samplingInterval: -1, queueSize: 4, deadbandType: 'Absolute', deadbandValue: 0.5 }).ok).toBe(true);
    expect(validateChannelParams('OPC UA', { endpointUrl: 'opc.tcp://127.0.0.1:4840', publishInterval: 10 }).ok).toBe(false);
  });

  it('SQL / RDB 支持 col/sql/kv 列地址与 JSON 路径并拒绝非法标识符', () => {
    expect(validateAddress('SQL / RDB', 'col:temperature').ok).toBe(true);
    expect(validateAddress('SQL / RDB', 'col:payload#sensor.temp').ok).toBe(true);
    expect(validateAddress('SQL / RDB', 'sql:avg_pressure').ok).toBe(true);
    expect(validateAddress('SQL / RDB', 'kv:LINE1_TEMP.01').ok).toBe(true);
    expect(validateAddress('SQL / RDB', 'temperature').ok).toBe(true);
    expect(validateAddress('SQL / RDB', 'col:123bad').ok).toBe(false);
    expect(validateAddress('SQL / RDB', 'col:temp; DROP TABLE x').ok).toBe(false);
    expect(validateAddress('SQL / RDB', 'col:payload#').ok).toBe(false);
    expect(validateAddress('SQL / RDB', 'kv:').ok).toBe(false);
    expect(validateAddress('SQL / RDB', 'kv:bad;sql').ok).toBe(false);
  });

  it('HTTP / REST API 支持 JSONPath、数组筛选、多端点覆盖、XML 与正则', () => {
    expect(validateAddress('HTTP / REST API', '$.data.temperature').ok).toBe(true);
    expect(validateAddress('HTTP / REST API', '$.items[code=TEMP_01].val').ok).toBe(true);
    expect(validateAddress('HTTP / REST API', '/api/v2/power#$.kw').ok).toBe(true);
    expect(validateAddress('HTTP / REST API', 'xml:DeviceStatus/Sensor@value').ok).toBe(true);
    expect(validateAddress('HTTP / REST API', 'regex:motor_rpm\\s+([0-9.]+)').ok).toBe(true);
    expect(validateAddress('HTTP / REST API', '/api/v2/power#').ok).toBe(false);
    expect(validateAddress('HTTP / REST API', '$.items[code=T1.val').ok).toBe(false);
    expect(validateAddress('HTTP / REST API', 'regex:[unclosed').ok).toBe(false);
    expect(validateAddress('HTTP / REST API', 'xml:').ok).toBe(false);
  });
});

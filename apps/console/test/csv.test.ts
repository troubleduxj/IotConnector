import { describe, it, expect } from 'vitest';
import { buildTagsCsv, parseCsvRfc4180, parseAndValidateTagCsv } from '../src/utils/csv';
import type { GatewayTag } from '../src/api';

describe('RFC-4180 CSV utilities & validation wizard', () => {
  it('round-trips quoted commas, escaped quotes, and MQTT # topic paths without truncation', () => {
    const tags: GatewayTag[] = [
      {
        id: 't1',
        channelId: 'mqtt-1',
        name: 'Line1.Temp',
        address: 'factory/line1/status#temp',
        dataType: 'Float',
        unit: '°C',
        scale: 1,
        offset: 0,
        description: 'Sensor, "main" zone',
      },
    ];
    const csv = buildTagsCsv(tags);
    const parsed = parseCsvRfc4180('\uFEFF' + csv);
    expect(parsed).toHaveLength(2);
    expect(parsed[1][0]).toBe('Line1.Temp');
    expect(parsed[1][1]).toBe('factory/line1/status#temp');
    expect(parsed[1][6]).toBe('Sensor, "main" zone');
  });

  it('validates protocol addresses, duplicate names, and invalid data types', () => {
    const csv = [
      'VariableName,Address,DataType,Unit,Scale,Offset,Description',
      'Temp1,40001,Float,°C,0.1,0,Valid tag',
      'Temp1,40002,Float,°C,1,0,Duplicate in CSV',
      'ExistingTag,40003,Float,°C,1,0,Already exists',
      'BadAddr,20001,Float,°C,1,0,Invalid Modbus 2xxxx',
      'BadType,40004,Complex128,°C,1,0,Unsupported type',
    ].join('\r\n');

    const res = parseAndValidateTagCsv(csv, 'Modbus TCP', 'mb-1', new Set(['ExistingTag']), 'CSV');
    expect(res.rows).toHaveLength(5);
    expect(res.validCount).toBe(1);
    expect(res.invalidCount).toBe(4);
    expect(res.rows[0].valid).toBe(true);
    expect(res.rows[1].errors.some((e) => e.includes('重复'))).toBe(true);
    expect(res.rows[2].errors.some((e) => e.includes('重复'))).toBe(true);
    expect(res.rows[3].errors.some((e) => e.includes('Modbus'))).toBe(true);
    expect(res.rows[4].errors.some((e) => e.includes('数据类型'))).toBe(true);
  });
});

import type { Protocol } from './types';

/**
 * 协议地址在线校验（PRD FR-M2-12）：按协议规则校验位号地址语法，
 * 与 Go 侧 12 种驱动及 protocolConfig.ts 语法示例保持完全一致。
 */

export interface AddressValidation {
  ok: boolean;
  error?: string;
  hint?: string;
}

const PROTOCOL_HINTS: Record<Protocol, string> = {
  'Modbus TCP': '0xxxx/1xxxx（线圈/离散输入）或 3xxxx/4xxxx（5位或6位寄存器，如 40001 / 400001）',
  'Siemens Profinet': 'DB<n>.Real<k> / DB<n>.DInt<k> / DB<n>.DBX<k>.<b> 或 MW<k> / IW<k> / Q<k>.<b>',
  'OPC UA': 'ns=<ns>;s=<字符串ID>、ns=<ns>;i=<数字ID> 或标准节点 i=<数字ID>',
  'Mitsubishi MELSEC': 'D<十进制> / M<十进制> / R<十进制> / ZR<十进制> / X<十六进制> / Y<十六进制> / W<十六进制> / B<十六进制>',
  'Omron FINS': 'D<k> / DM<k> / CIO<k>.<b> / W<k>[.<b>] / H<k>[.<b>] / HR<k> / AR<k>',
  'EtherNet/IP (Rockwell)': '符号名（Motor_Speed / Line1.Speed / Arr[0] / Program:MainProgram.Tag）或 SLC（N7:0）',
  'BACnet/IP': 'AI:<instance> / AO:<n> / AV:<n> / BI:<n> / BO:<n> / BV:<n> / MSI:<n>',
  'IEC 60870-5-104': 'IOA:<地址>（如 IOA:1001）',
  'MQTT / Sparkplug B': '主题#字段路径（如 factory/line1/status#temp）',
  'SNMP': '点分数字 OID（如 1.3.6.1.4.1.9.9.13.1.3.1.3.1）',
  'SQL / RDB': 'col:<列名>[#json.path]（宽表/增量）、kv:<键名>（纵表）、sql:<结果列名>（自定义只读查询）',
  'HTTP / REST API': '$.data.temp / $.items[code=T1].val / /api/power#$.kw / xml:Root/Node / regex:rpm\\s+([0-9.]+)',
};

export function addressHint(protocol: Protocol): string {
  return PROTOCOL_HINTS[protocol] ?? '参考协议文档';
}

export function validateAddress(protocol: Protocol, address: string, lang: 'zh' | 'en' = 'zh'): AddressValidation {
  const addr = address.trim();
  const pick = (zhMsg: string, enMsg: string): string => (lang === 'en' ? enMsg : zhMsg);
  if (!addr) return { ok: false, error: pick('地址不能为空', 'Address cannot be empty'), hint: addressHint(protocol) };

  switch (protocol) {
    case 'Modbus TCP': {
      if (!/^[0134]\d{4,5}$/.test(addr)) {
        return {
          ok: false,
          error: pick(
            'Modbus 地址须为 0/1/3/4 开头的 5~6 位数字（如 00001 / 30011 / 40001 / 400001）',
            'Modbus address must be 5-6 digits starting with 0, 1, 3, or 4 (e.g. 00001, 30011, 40001, 400001)',
          ),
          hint: addressHint(protocol),
        };
      }
      return { ok: true };
    }
    case 'Siemens Profinet': {
      if (/^[MIQ](?:[BWD]\d+|X?\d+\.[0-7])$/i.test(addr)) {
        return { ok: true };
      }
      const m = addr.match(/^DB(\d{1,4})\.(Real|DInt|Int|Word|DWord|Byte|DBW|DBD|DBB|DBX)(\d{1,5})(?:\.([0-7]))?$/i);
      if (!m) {
        return {
          ok: false,
          error: pick(
            'S7 地址格式：DB<号>.<类型><字节>[.<位>] 或 MW/IW/Q<偏移>，如 DB301.Real10 / DB301.DBX20.0 / MW0',
            'S7 address format: DB<n>.<Type><byte>[.<bit>] or MW/IW/Q<offset> (e.g. DB301.Real10, DB301.DBX20.0, MW0)',
          ),
          hint: addressHint(protocol),
        };
      }
      if (m[2].toUpperCase() === 'DBX' && m[4] === undefined) {
        return { ok: false, error: pick('DBX 位地址须带位号（如 DB301.DBX20.0）', 'DBX bit address requires a bit index (e.g. DB301.DBX20.0)'), hint: addressHint(protocol) };
      }
      if (m[2].toUpperCase() !== 'DBX' && m[4] !== undefined) {
        return { ok: false, error: pick('非位类型不接受位号后缀', 'Non-bit S7 type does not accept a bit suffix'), hint: addressHint(protocol) };
      }
      return { ok: true };
    }
    case 'OPC UA': {
      const m = addr.match(/^(?:ns=(\d+);)?(s=.+|i=\d+|g=[0-9a-f-]+|b=.+)$/i);
      if (!m) {
        return {
          ok: false,
          error: pick(
            'OPC UA NodeId 格式：ns=<命名空间>;s=<字符串>、ns=<命名空间>;i=<数字> 或 i=<数字>',
            'OPC UA NodeId format: ns=<namespace>;s=<string>, ns=<namespace>;i=<integer>, or i=<integer>',
          ),
          hint: addressHint(protocol),
        };
      }
      return { ok: true };
    }
    case 'Mitsubishi MELSEC': {
      if (/^(ZR|[DMR])\d{1,6}$/i.test(addr) || /^[XYBW][0-9A-F]{1,6}$/i.test(addr)) {
        return { ok: true };
      }
      return {
        ok: false,
        error: pick('MELSEC 地址格式：D100 / M10 / R100 / ZR100 / X1A / Y20 / W1F', 'MELSEC address format: D100 / M10 / R100 / ZR100 / X1A / Y20 / W1F'),
        hint: addressHint(protocol),
      };
    }
    case 'Omron FINS': {
      const m = addr.match(/^(DM|D|CIO|W|HR|H|AR)(\d{1,5})(?:\.(\d{1,2}))?$/i);
      if (!m) {
        return {
          ok: false,
          error: pick('FINS 地址格式：D100 / DM100 / CIO0.00 / W10.05 / H20 / HR00', 'FINS address format: D100 / DM100 / CIO0.00 / W10.05 / H20 / HR00'),
          hint: addressHint(protocol),
        };
      }
      if (m[3] !== undefined && Number(m[3]) > 15) {
        return { ok: false, error: pick('FINS 位号须在 0~15 之间', 'FINS bit index must be between 0 and 15'), hint: addressHint(protocol) };
      }
      return { ok: true };
    }
    case 'EtherNet/IP (Rockwell)': {
      const cipSeg = '[A-Za-z_][A-Za-z0-9_]*(?:\\[\\d+\\])*';
      const cipRe = new RegExp(`^(?:Program:[A-Za-z_][A-Za-z0-9_]*\\.)?${cipSeg}(?:\\.${cipSeg})*$`);
      const slcRe = /^[NBFTCRIO]\d+:\d+(?:\/\d{1,2})?$/i;
      if (cipRe.test(addr) || slcRe.test(addr)) return { ok: true };
      return {
        ok: false,
        error: pick(
          'EtherNet/IP 地址格式：Motor_Speed / Line1.Speed[0] / Program:MainProgram.MotorSpeed / N7:0',
          'EtherNet/IP address format: Motor_Speed / Line1.Speed[0] / Program:MainProgram.MotorSpeed / N7:0',
        ),
        hint: addressHint(protocol),
      };
    }
    case 'BACnet/IP': {
      if (/^(AI|AO|AV|BI|BO|BV|MI|MO|MV|MSI|MSO|MSV):\d+$/i.test(addr)) return { ok: true };
      return { ok: false, error: pick('BACnet 地址格式：AI:1 / AV:3 / BV:2 / MSI:1', 'BACnet address format: AI:1 / AV:3 / BV:2 / MSI:1'), hint: addressHint(protocol) };
    }
    case 'IEC 60870-5-104': {
      if (/^IOA:\d+$/i.test(addr)) return { ok: true };
      return { ok: false, error: pick('IEC104 地址格式：IOA:1001', 'IEC 104 address format: IOA:1001'), hint: addressHint(protocol) };
    }
    case 'MQTT / Sparkplug B': {
      const topic = addr.split('#')[0];
      if (!topic || /[\s+]/.test(topic)) {
        return {
          ok: false,
          error: pick(
            'MQTT 地址格式：主题#字段路径（如 factory/line1/status#temp；#后省略用通道缺省）',
            'MQTT address format: topic#jsonPath (e.g. factory/line1/status#temp)',
          ),
          hint: addressHint(protocol),
        };
      }
      return { ok: true };
    }
    case 'SNMP': {
      const normalized = addr.startsWith('.') ? addr.slice(1) : addr;
      if (/^\d+(\.\d+)+$/.test(normalized) && normalized.split('.').every((seg) => seg.length <= 10 && Number(seg) <= 4294967295)) {
        return { ok: true };
      }
      return {
        ok: false,
        error: pick('SNMP 地址格式：点分数字 OID，如 1.3.6.1.4.1.9.9.13.1.3.1.3.1', 'SNMP OID must be dot-separated integers (e.g. 1.3.6.1.4.1.9.9.13.1.3.1.3.1)'),
        hint: addressHint(protocol),
      };
    }
    case 'SQL / RDB': {
      if (/^kv:/i.test(addr)) {
        const key = addr.slice(3).trim();
        if (key && !/[\r\n;]/.test(key)) return { ok: true };
        return {
          ok: false,
          error: pick('纵表地址格式：kv:<键名>（不可包含分号或换行，如 kv:Temp_01）', 'Key-value address format: kv:<tagKey> (no semicolons/newlines, e.g. kv:Temp_01)'),
          hint: addressHint(protocol),
        };
      }
      const stripped = addr.replace(/^(?:col|sql):/i, '').trim();
      const hashIdx = stripped.indexOf('#');
      const colPart = (hashIdx >= 0 ? stripped.slice(0, hashIdx) : stripped).trim();
      const jsonPart = hashIdx >= 0 ? stripped.slice(hashIdx + 1).trim() : '';
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(colPart)) {
        return {
          ok: false,
          error: pick(
            '关系库列地址格式：col:<列名>[#json.path] / sql:<列名> / kv:<键名>（列名须为字母/下划线开头的合法 SQL 标识符）',
            'SQL/RDB address format: col:<column>[#json.path], sql:<column>, or kv:<key> (column must be a valid SQL identifier)',
          ),
          hint: addressHint(protocol),
        };
      }
      if (hashIdx >= 0 && !/^[A-Za-z0-9_.-]+$/.test(jsonPart)) {
        return {
          ok: false,
          error: pick('JSON 字段路径仅允许字母、数字、点号、下划线与连字符（如 col:payload#sensor.temp）', 'JSON path may only contain letters, digits, dots, underscores, and hyphens (e.g. col:payload#sensor.temp)'),
          hint: addressHint(protocol),
        };
      }
      return { ok: true };
    }
    case 'HTTP / REST API': {
      if (/[\r\n]/.test(addr)) {
        return { ok: false, error: pick('地址不可包含换行符', 'Address must not contain newlines'), hint: addressHint(protocol) };
      }
      let expr = addr;
      const hashIdx = addr.indexOf('#');
      if (hashIdx > 0) {
        const prefix = addr.slice(0, hashIdx).trim();
        if (prefix.startsWith('/') || /^https?:\/\//i.test(prefix)) {
          expr = addr.slice(hashIdx + 1).trim();
          if (!expr) {
            return {
              ok: false,
              error: pick('端点前缀 # 后缺少字段提取路径（如 /api/power#$.kw）', 'Missing field extraction path after # (e.g. /api/power#$.kw)'),
              hint: addressHint(protocol),
            };
          }
        }
      }
      if (/^regex:/i.test(expr)) {
        const pattern = expr.slice(6).trim();
        if (!pattern) {
          return { ok: false, error: pick('regex: 后须提供正则表达式', 'regex: requires a non-empty regular expression'), hint: addressHint(protocol) };
        }
        try {
          new RegExp(pattern);
          return { ok: true };
        } catch {
          return { ok: false, error: pick('无效的正则表达式语法', 'Invalid regular expression syntax'), hint: addressHint(protocol) };
        }
      }
      if (/^xml:/i.test(expr)) {
        const xmlPath = expr.slice(4).trim();
        if (!xmlPath || /\s/.test(xmlPath)) {
          return { ok: false, error: pick('XML 路径格式：xml:Root/Node 或 xml:Root/Sensor@value', 'XML path format: xml:Root/Node or xml:Root/Sensor@value'), hint: addressHint(protocol) };
        }
        return { ok: true };
      }
      const jsonExpr = expr.replace(/^json:/i, '').trim();
      if (!jsonExpr) {
        return { ok: false, error: pick('JSONPath 不能为空', 'JSONPath cannot be empty'), hint: addressHint(protocol) };
      }
      let depth = 0;
      for (const ch of jsonExpr) {
        if (ch === '[') depth += 1;
        else if (ch === ']') depth -= 1;
        if (depth < 0) {
          return { ok: false, error: pick('JSONPath 中括号不匹配', 'Unbalanced brackets in JSONPath'), hint: addressHint(protocol) };
        }
      }
      if (depth !== 0) {
        return { ok: false, error: pick('JSONPath 缺少闭合中括号 ]', 'Unclosed bracket in JSONPath'), hint: addressHint(protocol) };
      }
      return { ok: true };
    }
    default:
      return { ok: true };
  }
}

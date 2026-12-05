import type { DeviceTemplateTag } from '../../api';

const TPL_VAR_RE = /\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}/g;
const DEFAULT_VAR_HINTS: Record<string, string> = {
  db: '301',
  prefix: 'Line1',
};

const OFFSET_PROTOCOLS = new Set([
  'Modbus TCP',
  'Mitsubishi MELSEC',
  'Omron FINS',
  'IEC 60870-5-104',
  'BACnet/IP',
]);

export function supportsAddressOffset(protocol: string): boolean {
  return OFFSET_PROTOCOLS.has(protocol);
}

export function extractTemplateVars(tags: DeviceTemplateTag[]): string[] {
  const seen = new Set<string>();
  for (const tag of tags) {
    for (const match of tag.address.matchAll(TPL_VAR_RE)) {
      if (match[1]) seen.add(match[1]);
    }
  }
  return Array.from(seen).sort();
}

export function defaultVarValue(name: string): string {
  return DEFAULT_VAR_HINTS[name.toLowerCase()] ?? '';
}

export function previewTemplateAddress(
  protocol: string,
  rawAddr: string,
  vars: Record<string, string>,
  offset: number,
): { address: string; error?: string } {
  const resolved = rawAddr.replace(TPL_VAR_RE, (full, name: string) => {
    const provided = vars[name]?.trim();
    if (provided) return provided;
    const fallback = DEFAULT_VAR_HINTS[name.toLowerCase()];
    return fallback ?? full;
  });
  if (/\{\{\s*[A-Za-z_][A-Za-z0-9_]*\s*\}\}/.test(resolved)) {
    return { address: resolved, error: '未填充占位符' };
  }
  if (!offset || !Number.isFinite(offset)) {
    return { address: resolved };
  }
  const intOff = Math.trunc(offset);
  const trimmed = resolved.trim();
  switch (protocol) {
    case 'Modbus TCP': {
      const m = trimmed.match(/^([0134])(\d{4,5})$/);
      if (!m) return { address: trimmed };
      const idx = Number(m[2]) + intOff;
      const maxIdx = m[2].length === 5 ? 65535 : 9999;
      if (idx < 1 || idx > maxIdx) return { address: trimmed, error: '越界' };
      return { address: `${m[1]}${String(idx).padStart(m[2].length, '0')}` };
    }
    case 'Mitsubishi MELSEC': {
      const dm = trimmed.match(/^(ZR|[DMR])(\d{1,6})$/i);
      if (dm) {
        const idx = Number(dm[2]) + intOff;
        if (idx < 0) return { address: trimmed, error: '越界' };
        return { address: `${dm[1].toUpperCase()}${idx}` };
      }
      const hm = trimmed.match(/^([XYBW])([0-9A-F]{1,6})$/i);
      if (hm) {
        const idx = parseInt(hm[2], 16) + intOff;
        if (idx < 0) return { address: trimmed, error: '越界' };
        return { address: `${hm[1].toUpperCase()}${idx.toString(16).toUpperCase()}` };
      }
      return { address: trimmed };
    }
    case 'Omron FINS': {
      const fm = trimmed.match(/^(DM|D|CIO|W|HR|H|AR)(\d{1,5})(\.\d{1,2})?$/i);
      if (!fm) return { address: trimmed };
      const idx = Number(fm[2]) + intOff;
      if (idx < 0) return { address: trimmed, error: '越界' };
      return { address: `${fm[1].toUpperCase()}${idx}${fm[3] ?? ''}` };
    }
    case 'IEC 60870-5-104': {
      const im = trimmed.match(/^IOA:(\d+)$/i);
      if (!im) return { address: trimmed };
      const idx = Number(im[1]) + intOff;
      if (idx < 0) return { address: trimmed, error: '越界' };
      return { address: `IOA:${idx}` };
    }
    case 'BACnet/IP': {
      const bm = trimmed.match(/^(AI|AO|AV|BI|BO|BV|MI|MO|MV|MSI|MSO|MSV):(\d+)$/i);
      if (!bm) return { address: trimmed };
      const idx = Number(bm[2]) + intOff;
      if (idx < 0) return { address: trimmed, error: '越界' };
      return { address: `${bm[1].toUpperCase()}:${idx}` };
    }
    default:
      return { address: trimmed };
  }
}

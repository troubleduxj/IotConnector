import { validateAddress, type Protocol } from '../shared';
import type { GatewayTag } from '../api';

export const TAG_DATA_TYPES = ['Bool', 'Int16', 'UInt16', 'Int32', 'Float', 'Double', 'String'] as const;

/**
 * RFC-4180 完整 CSV 解析器：支持双引号转义 ""、引号内逗号与换行、UTF-8 BOM 及 MQTT '#' 通配符。
 */
export function parseCsvRfc4180(raw: string): string[][] {
  const text = raw.replace(/^\uFEFF/, '');
  const rows: string[][] = [];
  let row: string[] = [];
  let field = '';
  let inQuotes = false;

  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i];
    if (inQuotes) {
      if (ch === '"') {
        if (text[i + 1] === '"') {
          field += '"';
          i += 1;
        } else {
          inQuotes = false;
        }
      } else {
        field += ch;
      }
      continue;
    }

    if (ch === '"' && field === '') {
      inQuotes = true;
    } else if (ch === ',') {
      row.push(field.trim());
      field = '';
    } else if (ch === '\r') {
      if (text[i + 1] === '\n') i += 1;
      row.push(field.trim());
      if (row.some((cell) => cell !== '')) rows.push(row);
      row = [];
      field = '';
    } else if (ch === '\n') {
      row.push(field.trim());
      if (row.some((cell) => cell !== '')) rows.push(row);
      row = [];
      field = '';
    } else {
      field += ch;
    }
  }
  row.push(field.trim());
  if (row.some((cell) => cell !== '')) rows.push(row);
  return rows;
}

export function escapeCsvCell(value: string | number | undefined | null): string {
  const text = value === undefined || value === null ? '' : String(value);
  if (/[",\r\n#]/.test(text)) {
    return `"${text.replace(/"/g, '""')}"`;
  }
  return text;
}

export function buildTagsCsv(tags: GatewayTag[]): string {
  const headers = ['VariableName', 'Address', 'DataType', 'Unit', 'Scale', 'Offset', 'Description'];
  const lines = tags.map((tag) =>
    [
      escapeCsvCell(tag.name),
      escapeCsvCell(tag.address),
      escapeCsvCell(tag.dataType),
      escapeCsvCell(tag.unit),
      escapeCsvCell(tag.scale),
      escapeCsvCell(tag.offset),
      escapeCsvCell(tag.description ?? ''),
    ].join(','),
  );
  return [headers.join(','), ...lines].join('\r\n');
}

/** 使用 Blob + ObjectURL 下载 CSV，彻底解决 data: URL 在遇到 MQTT '#' 通配符时截断的问题 */
export function downloadBlobCsv(filename: string, csvContent: string): void {
  const blob = new Blob(['\uFEFF' + csvContent], { type: 'text/csv;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export interface CsvTagPreviewRow {
  lineNumber: number;
  name: string;
  address: string;
  dataType: string;
  unit: string;
  scale: number;
  offset: number;
  description: string;
  valid: boolean;
  errors: string[];
  payload: Omit<GatewayTag, 'id'>;
}

export interface CsvTagValidationResult {
  rows: CsvTagPreviewRow[];
  validCount: number;
  invalidCount: number;
}

export function parseAndValidateTagCsv(
  content: string,
  protocol: Protocol,
  channelId: string,
  existingNames: Set<string>,
  defaultDescription: string,
): CsvTagValidationResult {
  const matrix = parseCsvRfc4180(content);
  if (matrix.length <= 1) {
    return { rows: [], validCount: 0, invalidCount: 0 };
  }
  const seenNames = new Set<string>();
  const rows: CsvTagPreviewRow[] = [];

  for (let i = 1; i < matrix.length; i += 1) {
    const cols = matrix[i];
    const name = cols[0] ?? '';
    const address = cols[1] ?? '';
    const rawType = cols[2] || 'Float';
    const unit = cols[3] ?? '';
    const rawScale = cols[4] ?? '';
    const rawOffset = cols[5] ?? '';
    const description = cols[6] ?? defaultDescription;

    const errors: string[] = [];
    if (!name) errors.push('位号名不能为空');
    else if (existingNames.has(name)) errors.push('位号名与通道已有位号重复');
    else if (seenNames.has(name)) errors.push('CSV 内部位号名重复');
    if (name) seenNames.add(name);

    if (!address) {
      errors.push('协议地址不能为空');
    } else {
      const addrCheck = validateAddress(protocol, address);
      if (!addrCheck.ok) errors.push(addrCheck.error ?? '地址语法不合法');
    }

    const dataType = (TAG_DATA_TYPES as readonly string[]).includes(rawType) ? rawType : '';
    if (!dataType) errors.push(`不支持的数据类型 "${rawType}"`);

    const scale = rawScale === '' ? 1 : Number(rawScale);
    if (!Number.isFinite(scale)) errors.push(`无效标度 "${rawScale}"`);
    const offset = rawOffset === '' ? 0 : Number(rawOffset);
    if (!Number.isFinite(offset)) errors.push(`无效偏移 "${rawOffset}"`);

    rows.push({
      lineNumber: i + 1,
      name,
      address,
      dataType: dataType || rawType,
      unit,
      scale: Number.isFinite(scale) ? scale : 1,
      offset: Number.isFinite(offset) ? offset : 0,
      description,
      valid: errors.length === 0,
      errors,
      payload: {
        channelId,
        name,
        address,
        dataType: dataType || 'Float',
        unit,
        scale: Number.isFinite(scale) ? scale : 1,
        offset: Number.isFinite(offset) ? offset : 0,
        description,
      },
    });
  }

  const validCount = rows.filter((r) => r.valid).length;
  return { rows, validCount, invalidCount: rows.length - validCount };
}

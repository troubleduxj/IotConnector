import { describe, expect, it } from 'vitest';
import { formatLocalDateTimeInput } from '../src/views/Historian';

describe('formatLocalDateTimeInput', () => {
  it('按本地时区输出 YYYY-MM-DDTHH:mm 而非 UTC 偏移值', () => {
    const sample = new Date(2026, 11, 3, 9, 5, 42); // 2026-12-03 09:05:42 local
    expect(formatLocalDateTimeInput(sample)).toBe('2026-12-03T09:05');
  });

  it('两位数月份与分钟保持零填充', () => {
    const sample = new Date(2026, 0, 7, 23, 59, 0); // 2026-01-07 23:59 local
    expect(formatLocalDateTimeInput(sample)).toBe('2026-01-07T23:59');
  });
});

import { describe, it, expect } from 'vitest';
import { resolveTheme } from '../src/theme';

describe('theme utilities', () => {
  it('resolves explicit light and dark preferences deterministically', () => {
    expect(resolveTheme('light')).toBe('light');
    expect(resolveTheme('dark')).toBe('dark');
  });

  it('falls back to light when matchMedia is unavailable in node test env', () => {
    expect(resolveTheme('system')).toBe('light');
  });
});

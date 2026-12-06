import { describe, expect, it } from 'vitest';
import { dictionaries } from '../src/i18n';

function extractPlaceholders(text: string): string[] {
  const matches = [...text.matchAll(/\{([A-Za-z0-9_]+)\}/g)].map((m) => m[1]);
  return [...new Set(matches)].sort();
}

describe('i18n dictionary parity (zh <-> en)', () => {
  it('has identical key sets with no missing translations', () => {
    const zhKeys = Object.keys(dictionaries.zh).sort();
    const enKeys = Object.keys(dictionaries.en).sort();
    const missingInEn = zhKeys.filter((k) => !(k in dictionaries.en));
    const missingInZh = enKeys.filter((k) => !(k in dictionaries.zh));
    expect(missingInEn, `Keys present in zh but missing in en: ${missingInEn.join(', ')}`).toEqual([]);
    expect(missingInZh, `Keys present in en but missing in zh: ${missingInZh.join(', ')}`).toEqual([]);
  });

  it('has non-empty values and matching interpolation placeholders across zh and en', () => {
    for (const [key, zhVal] of Object.entries(dictionaries.zh)) {
      const enVal = dictionaries.en[key];
      expect(zhVal.trim().length, `Empty zh value for ${key}`).toBeGreaterThan(0);
      expect(enVal.trim().length, `Empty en value for ${key}`).toBeGreaterThan(0);
      expect(
        extractPlaceholders(enVal),
        `Placeholder mismatch for key "${key}" (zh="${zhVal}" vs en="${enVal}")`,
      ).toEqual(extractPlaceholders(zhVal));
    }
  });
});

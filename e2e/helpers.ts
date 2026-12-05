import { expect, type Page } from '@playwright/test';

export const E2E_USER = process.env.E2E_USER ?? process.env.GATEWAY_USER ?? 'admin';
export const E2E_PASSWORD = process.env.E2E_PASSWORD ?? process.env.GATEWAY_PASSWORD ?? '';

export interface ConsoleGuard {
  errors: string[];
  assertClean: () => void;
}

/**
 * 监听页面 Console Error 与未捕获 PageError（含严格 CSP 违规检测）。
 */
export function attachConsoleGuard(page: Page): ConsoleGuard {
  const errors: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error') {
      const loc = msg.location()?.url ? ` (${msg.location().url})` : '';
      errors.push(`[console.error] ${msg.text()}${loc}`);
    }
  });
  page.on('pageerror', (err) => {
    errors.push(`[pageerror] ${err.message}`);
  });
  return {
    errors,
    assertClean: () => {
      expect(errors, `Expected zero console/CSP/page errors, got:\n${errors.join('\n')}`).toEqual([]);
    },
  };
}

/**
 * 通用登录辅助并等待主导航就绪。
 */
export async function loginAsE2EUser(page: Page): Promise<void> {
  await page.goto('/');
  await page.locator('input').first().fill(E2E_USER);
  await page.locator('input[type="password"]').first().fill(E2E_PASSWORD);
  await page.getByRole('button', { name: /登录|登\s*录/i }).click();
  await expect(page.locator('nav')).toContainText(/仪表盘|Dashboard/i, { timeout: 10_000 });
}

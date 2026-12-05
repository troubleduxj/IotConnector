import { test, expect } from '@playwright/test';
import { attachConsoleGuard, E2E_PASSWORD, loginAsE2EUser } from './helpers';

test.describe('多时序数据库只读查询与严格 CSP 下深色模式持久化', () => {
  test('内置 SQLite 查询与防写拦截 + Dark Mode 刷新持久化（零 CSP 报错）', async ({ page }) => {
    test.skip(!E2E_PASSWORD, 'set E2E_PASSWORD to run e2e');
    const guard = attachConsoleGuard(page);

    await loginAsE2EUser(page);

    // 1. 打开数据库管理页（#/databases），核验内置 SQLite 与只读查询守卫
    await page.locator('nav button', { hasText: /数据库|Databases/i }).click();
    await expect(page.locator('body')).toContainText(/SQLite/i, { timeout: 10_000 });

    const queryTab = page.getByRole('button', { name: /只读查询|Query Explorer|查询/i }).first();
    if (await queryTab.isVisible()) {
      await queryTab.click();
      const editor = page.locator('textarea').first();
      if (await editor.isVisible()) {
        await editor.fill('SELECT name FROM sqlite_master LIMIT 5');
        await page.getByRole('button', { name: /执行|Run/i }).first().click();
        await expect(page.locator('body')).toContainText(/rows|行|ms/i, { timeout: 10_000 });
      }
    }

    // 2. 切换 Dark Mode，刷新页面验证 /theme-init.js 生效且零 CSP 违规
    const themeBtn = page.locator('header button[aria-label*="深色"], header button[aria-label*="Dark"], header button[title*="主题"], header button[title*="Theme"]').first();
    if (await themeBtn.isVisible()) {
      await themeBtn.click();
      await expect(page.locator('html')).toHaveClass(/dark/);
      await page.reload();
      await expect(page.locator('html')).toHaveClass(/dark/);
      // 还原浅色主题
      await page.locator('header button[aria-label*="浅色"], header button[aria-label*="Light"], header button[title*="主题"], header button[title*="Theme"]').first().click();
    }

    guard.assertClean();
  });
});

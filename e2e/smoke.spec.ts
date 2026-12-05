import { test, expect } from '@playwright/test';
import { attachConsoleGuard, E2E_PASSWORD, E2E_USER, loginAsE2EUser } from './helpers';

/**
 * 核心链路冒烟：
 *  ① 登录（含 0 CSP / 0 ConsoleError 严格断言）→ ② 仪表盘加载 → ③ 采集调度页实时指标
 *  ④ 设备管理列表与通道编辑页 → ⑤ 历史查询：Bool 位号统计行 latest 为 true/false 而非 0/1
 */
test.describe('Factory Bridge 核心链路冒烟', () => {
  test('登录 → 调度 → 设备 → Bool 历史（零 CSP 与控制台错误）', async ({ page }) => {
    test.skip(!E2E_PASSWORD, 'set E2E_PASSWORD (or GATEWAY_PASSWORD) to run e2e');
    const guard = attachConsoleGuard(page);

    await loginAsE2EUser(page);
    await expect(page.locator('main h1').first()).toContainText(/仪表盘|Dashboard/i);

    // ② 采集调度：真实引擎 KPI
    await page.locator('nav button', { hasText: /采集调度|Scheduler/i }).click();
    await expect(page.locator('main h1').first()).toContainText(/采集调度|Scheduler/i);
    await expect(page.locator('body')).toContainText(/平均周期延迟|Avg Cycle/i, { timeout: 10_000 });

    // ②b 设备管理：列表表头与通道编辑页可正常打开
    await page.locator('nav button', { hasText: /设备管理|Devices/i }).click();
    await expect(page.locator('table thead')).toContainText(/位号数|Tags/i, { timeout: 10_000 });
    const editBtn = page.locator('button[aria-label="编辑"], button[aria-label="Edit"]').first();
    await expect(editBtn).toBeVisible({ timeout: 10_000 });
    await editBtn.click();
    await expect(page).toHaveURL(/#\/devices\/[^?]+\?mode=edit/);
    await expect(page.getByText('设备级驱动灰度')).toHaveCount(0);

    // ③ 历史查询：选 Bool 位号（SUB.CB1Closed）统计行显示 true/false
    await page.locator('nav button', { hasText: /历史查询|Historian/i }).click();
    await expect(page.locator('main h1').first()).toContainText(/历史查询|Historian/i);
    const search = page.locator('input[placeholder*="搜索"], input[placeholder*="Search"]').first();
    await search.waitFor({ state: 'visible', timeout: 10_000 });
    await search.fill('CB1Closed');
    const row = page.locator('text=SUB.CB1Closed').first();
    await row.waitFor({ state: 'visible', timeout: 10_000 });
    await row.click();
    const statTable = page.locator('table', { hasText: /最新值|Latest/i });
    await expect(statTable).toContainText('SUB.CB1Closed', { timeout: 15_000 });
    const cellText = await statTable.locator('tr', { hasText: 'SUB.CB1Closed' }).first().innerText();
    expect(cellText).toMatch(/true|false/);
    expect(cellText).toContain('—');

    guard.assertClean();
  });

  test('登录失败锁定提示与退出', async ({ page }) => {
    await page.goto('/');
    await page.locator('input').first().fill(E2E_USER);
    await page.locator('input[type="password"]').first().fill('wrong-pass-123');
    await page.locator('input[type="password"]').first().press('Enter');
    await expect(page.locator('body')).toContainText(/口令|错误|失败|锁定|invalid/i, { timeout: 8_000 });
  });
});

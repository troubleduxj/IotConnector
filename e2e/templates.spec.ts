import { test, expect } from '@playwright/test';
import { attachConsoleGuard, E2E_PASSWORD, loginAsE2EUser } from './helpers';

test.describe('设备点表模板库全链路闭环', () => {
  test('浏览内置模板 → 变量替换一键建通道 → 逆向存为自定义模板 → 清理', async ({ page }) => {
    test.skip(!E2E_PASSWORD, 'set E2E_PASSWORD to run e2e');
    const guard = attachConsoleGuard(page);

    await loginAsE2EUser(page);
    await page.locator('nav button', { hasText: /设备管理|Devices/i }).click();

    // 1. 切换至「点表模板库」标签，验证内置 8 套模板加载
    await page.getByRole('tab', { name: /点表模板库|Device Templates/i }).click();
    await expect(page.locator('body')).toContainText('三相智能电力仪表', { timeout: 10_000 });
    await expect(page.locator('body')).toContainText('Siemens S7-1500 标准产线工位');

    // 2. 从 S7-1500 模板创建新通道，填变量 db=302 并确认实时预览显示 DB302.Real0
    const s7Card = page.locator('div.rounded-xl', { hasText: 'Siemens S7-1500 标准产线工位' }).first();
    await s7Card.getByRole('button', { name: /从此模板建设备|Create Channel/i }).click();

    const modal = page.locator('[role="dialog"]').last();
    const chName = `E2E-S7-${Date.now()}`;
    await modal.locator('#apply-ch-name').fill(chName);
    await modal.locator('#apply-ch-host').fill('127.0.0.1');
    const dbInput = modal.locator('#apply-var-db');
    await dbInput.fill('302');
    await expect(modal).toContainText('DB302.Real0');
    await expect(modal).toContainText(`${chName}.CycleTime`);

    await modal.getByRole('button', { name: /创建通道并生成 8 个位号|Create Channel & 8 Tags/i }).click();
    await expect(page.locator('table', { hasText: chName })).toBeVisible({ timeout: 10_000 });

    // 3. 进入新通道详情，验证 8 个位号落库，并将其逆向「存为模板」
    const chRow = page.locator('tr', { hasText: chName }).first();
    await expect(chRow).toContainText('8');
    await chRow.locator('button[aria-label="编辑"], button[aria-label="Edit"]').click();

    const customTplName = `E2E自定义模板-${Date.now()}`;
    await page.getByRole('button', { name: /存为模板|Save as Template/i }).click();
    const saveModal = page.locator('[role="dialog"]').last();
    await saveModal.locator('#tpl-name').fill(customTplName);
    await saveModal.getByRole('button', { name: /保存|Save/i }).click();
    await expect(page.locator('body')).toContainText(customTplName, { timeout: 10_000 });

    // 清理测试通道
    await page.locator('button[aria-label="删除通道"], button[aria-label="Delete channel"]').click();
    await page.locator('[role="dialog"]').last().getByRole('button', { name: /确定|确认|删除|OK|Confirm|Delete/i }).click();

    // 4. 回到模板库验证自定义模板存在，然后删除清理
    await page.getByRole('tab', { name: /点表模板库|Device Templates/i }).click();
    const customCard = page.locator('div.rounded-xl', { hasText: customTplName }).first();
    await expect(customCard).toBeVisible({ timeout: 10_000 });
    await customCard.locator('button[aria-label="删除"], button[aria-label="Delete"]').click();
    await page.locator('[role="dialog"]').last().getByRole('button', { name: /确定|确认|删除|OK|Confirm|Delete/i }).click();
    await expect(page.locator('body')).not.toContainText(customTplName, { timeout: 10_000 });

    guard.assertClean();
  });
});

import { test, expect } from '@playwright/test';
import { attachConsoleGuard, E2E_PASSWORD, loginAsE2EUser } from './helpers';

test.describe('新协议表单与位号批量编辑/删除闭环', () => {
  test('OPC UA 通道动态参数 + 原子批量创建/多选编辑/多选删除', async ({ page }) => {
    test.skip(!E2E_PASSWORD, 'set E2E_PASSWORD to run e2e');
    const guard = attachConsoleGuard(page);

    await loginAsE2EUser(page);
    await page.locator('nav button', { hasText: /设备管理|Devices/i }).click();
    await expect(page.locator('table thead')).toBeVisible({ timeout: 10_000 });

    // 1. 新增 OPC UA 通道
    const chName = `E2E-OPC-${Date.now()}`;
    await page.getByRole('button', { name: /新增通道|Add Channel/i }).click();
    await page.locator('#new-ch-name').fill(chName);
    await page.locator('#new-ch-proto').selectOption('OPC UA');
    await page.locator('#new-ch-host').fill('127.0.0.1');
    await page.locator('#new-ch-port').fill('4849');
    await page.getByRole('button', { name: /创建并连接|Create/i }).click();

    // 进入编辑页验证默认 Subscription 参数与自动 endpointUrl
    const row = page.locator('tr', { hasText: chName }).first();
    await expect(row).toBeVisible({ timeout: 10_000 });
    await row.locator('button[aria-label="编辑"], button[aria-label="Edit"]').click();
    await expect(page.locator('#ch-param-endpointUrl')).toHaveValue('opc.tcp://127.0.0.1:4849');
    await expect(page.locator('#ch-param-acquisitionMode')).toHaveValue('subscription');
    await expect(page.locator('#ch-param-publishInterval')).toBeVisible();

    // 获取刚创建的 channelId（从 URL 提取）并通过 API 原子批量创建 3 个测试位号
    const url = page.url();
    const match = url.match(/#\/devices\/([^?]+)/);
    expect(match).toBeTruthy();
    const channelId = decodeURIComponent(match![1]);

    const batchRes = await page.evaluate(
      async ({ cid, prefix }) => {
        const token = sessionStorage.getItem('fb_token') || localStorage.getItem('fb_token') || '';
        const res = await fetch('/api/tags/batch', {
          method: 'POST',
          headers: { 'content-type': 'application/json', authorization: `Bearer ${token}` },
          body: JSON.stringify({
            channelId: cid,
            skipDuplicates: true,
            tags: [
              { name: `${prefix}.Temp`, address: 'ns=2;s=Line.Temp', dataType: 'Float', unit: '', scale: 1, offset: 0 },
              { name: `${prefix}.Press`, address: 'ns=2;s=Line.Press', dataType: 'Float', unit: '', scale: 1, offset: 0 },
              { name: `${prefix}.Status`, address: 'i=2258', dataType: 'String', unit: '', scale: 1, offset: 0 },
            ],
          }),
        });
        return { status: res.status, body: await res.json() };
      },
      { cid: channelId, prefix: chName },
    );
    expect(batchRes.status).toBe(201);
    expect(batchRes.body.createdCount).toBe(3);

    // 刷新页面进入位号映射页签，验证 3 条位号渲染
    await page.reload();
    await page.getByRole('tab', { name: /位号|Tags/i }).click();
    await expect(page.locator('table tbody tr')).toHaveCount(3, { timeout: 10_000 });

    // 2. 全选当前页位号 → 批量编辑单位为 °C、标度为 0.1
    await page.locator('thead input[type="checkbox"]').check();
    await expect(page.locator('body')).toContainText(/已选中 3 个位号|3 tags selected/i);
    await page.getByRole('button', { name: /批量编辑|Batch Edit/i }).click();

    const modal = page.locator('[role="dialog"]').last();
    await expect(modal).toBeVisible();
    await modal.locator('label', { hasText: /单位|Unit/i }).locator('input[type="checkbox"]').check();
    await modal.locator('input[aria-label="单位"], input[aria-label="Unit"]').fill('°C');
    await modal.locator('label', { hasText: /标度|Scale/i }).locator('input[type="checkbox"]').check();
    await modal.locator('input[aria-label*="标度"], input[aria-label*="Scale"]').fill('0.1');
    await modal.getByRole('button', { name: /应用至 3 个位号|Apply to 3 Tags/i }).click();

    await expect(page.locator('table tbody')).toContainText('°C', { timeout: 10_000 });
    await expect(page.locator('table tbody')).toContainText('×0.1');

    // 3. 多选前 2 个位号 → 批量删除 → 仅剩 1 条
    await page.locator('thead input[type="checkbox"]').uncheck();
    await page.locator('tbody input[type="checkbox"]').nth(0).check();
    await page.locator('tbody input[type="checkbox"]').nth(1).check();
    await page.getByRole('button', { name: /批量删除|Batch Delete/i }).click();
    const confirmModal = page.locator('[role="dialog"]').last();
    await confirmModal.getByRole('button', { name: /确定|确认|删除|OK|Confirm|Delete/i }).click();
    await expect(page.locator('table tbody tr')).toHaveCount(1, { timeout: 10_000 });

    // 清理测试通道
    await page.locator('button[aria-label="删除通道"], button[aria-label="Delete channel"]').click();
    await page.locator('[role="dialog"]').last().getByRole('button', { name: /确定|确认|删除|OK|Confirm|Delete/i }).click();

    guard.assertClean();
  });
});

import { expect, test } from '@playwright/test';
import { attachConsoleGuard, loginAsE2EUser } from './helpers';

test('MCP AI access panel: issue Agent API Key, call live /mcp tools, enforce read-only & revoke', async ({ page, request }) => {
  const guard = attachConsoleGuard(page);
  await loginAsE2EUser(page);

  // 1. Open 系统配置 → AI / MCP 接入
  await page.locator('nav').getByText(/系统配置|System/i).first().click();
  await page.getByTestId('sys-tab-mcp').click();

  const endpointText = (await page.getByTestId('mcp-endpoint-url').textContent())?.trim() ?? '';
  expect(endpointText).toMatch(/\/mcp$/);
  await expect(page.getByText(/get_gateway_health/)).toBeVisible();

  // 2. Issue a dedicated viewer Agent API Key from the UI
  const keyName = `e2e-agent-${Date.now()}`;
  await page.getByTestId('mcp-key-name-input').fill(keyName);
  await page.getByTestId('mcp-key-role-select').selectOption('viewer');
  await page.getByTestId('mcp-issue-key-btn').click();

  await expect(page.getByTestId('mcp-revealed-key-banner')).toBeVisible({ timeout: 10_000 });
  const plaintextKey = (await page.getByTestId('mcp-plaintext-key').textContent())?.trim() ?? '';
  expect(plaintextKey).toMatch(/^fbk_[A-Za-z0-9_-]{20,}$/);

  // Snippet should auto-interpolate the newly issued key for one-click copy
  await expect(page.getByTestId('mcp-client-snippet')).toContainText(plaintextKey);

  // 3. Act as an external Streamable HTTP MCP Client using the issued Agent API Key
  const initRes = await request.post('/mcp', {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${plaintextKey}`,
    },
    data: {
      jsonrpc: '2.0',
      id: 1,
      method: 'initialize',
      params: { protocolVersion: '2025-03-26', clientInfo: { name: 'playwright-mcp-client', version: '1.0' } },
    },
  });
  expect(initRes.status()).toBe(200);
  const sessionId = initRes.headers()['mcp-session-id'];
  expect(sessionId).toMatch(/^mcp_/);
  const initBody = await initRes.json();
  expect(initBody.result?.serverInfo?.name).toContain('FactoryBridge');

  const notifRes = await request.post('/mcp', {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${plaintextKey}`,
      'Mcp-Session-Id': sessionId,
    },
    data: { jsonrpc: '2.0', method: 'notifications/initialized' },
  });
  expect(notifRes.status()).toBe(202);

  // tools/list as viewer: read-only tools visible, write & privileged tools hidden
  const listRes = await request.post('/mcp', {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${plaintextKey}`,
      'Mcp-Session-Id': sessionId,
    },
    data: { jsonrpc: '2.0', id: 2, method: 'tools/list' },
  });
  expect(listRes.status()).toBe(200);
  const listBody = await listRes.json();
  const toolNames: string[] = (listBody.result?.tools ?? []).map((item: { name: string }) => item.name);
  expect(toolNames).toContain('get_gateway_health');
  expect(toolNames).toContain('list_channels');
  expect(toolNames).toContain('list_tags');
  expect(toolNames).toContain('read_live_values');
  expect(toolNames).toContain('list_device_templates');
  expect(toolNames).not.toContain('write_tag_value');
  expect(toolNames).not.toContain('ack_alarm');
  expect(toolNames).not.toContain('query_database_readonly');

  // tools/call get_gateway_health succeeds
  const healthRes = await request.post('/mcp', {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${plaintextKey}`,
      'Mcp-Session-Id': sessionId,
    },
    data: { jsonrpc: '2.0', id: 3, method: 'tools/call', params: { name: 'get_gateway_health', arguments: {} } },
  });
  expect(healthRes.status()).toBe(200);
  const healthBody = await healthRes.json();
  expect(healthBody.result?.isError).toBeFalsy();
  expect(healthBody.result?.content?.[0]?.text).toContain('uptimeSec');

  // Direct call to write_tag_value must be hard-rejected (-32003 Forbidden)
  const writeAttemptRes = await request.post('/mcp', {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${plaintextKey}`,
      'Mcp-Session-Id': sessionId,
    },
    data: {
      jsonrpc: '2.0',
      id: 4,
      method: 'tools/call',
      params: { name: 'write_tag_value', arguments: { tagId: 'tag-1', value: 42 } },
    },
  });
  expect(writeAttemptRes.status()).toBe(200);
  const writeAttemptBody = await writeAttemptRes.json();
  expect(writeAttemptBody.error?.code).toBe(-32003);

  // resources/read factorybridge://overview succeeds
  const resRead = await request.post('/mcp', {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${plaintextKey}`,
      'Mcp-Session-Id': sessionId,
    },
    data: { jsonrpc: '2.0', id: 5, method: 'resources/read', params: { uri: 'factorybridge://overview' } },
  });
  expect(resRead.status()).toBe(200);
  const resBody = await resRead.json();
  expect(resBody.result?.contents?.[0]?.text).toContain('FactoryBridge');

  // DELETE /mcp closes the session cleanly (204)
  const delSess = await request.delete('/mcp', {
    headers: {
      Authorization: `Bearer ${plaintextKey}`,
      'Mcp-Session-Id': sessionId,
    },
  });
  expect(delSess.status()).toBe(204);

  // 4. Revoke the key via the Console UI and confirm immediate 401 rejection
  const row = page.locator('tr', { hasText: keyName });
  await expect(row).toBeVisible();
  await row.getByRole('button', { name: /吊销|Revoke/i }).click();
  await page.getByRole('dialog').getByRole('button', { name: /吊销|Revoke/i }).click();
  await expect(row).toHaveCount(0, { timeout: 10_000 });

  const afterRevokeRes = await request.post('/mcp', {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${plaintextKey}`,
    },
    data: { jsonrpc: '2.0', id: 6, method: 'ping' },
  });
  expect(afterRevokeRes.status()).toBe(401);

  guard.assertClean();
});

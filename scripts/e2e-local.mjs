#!/usr/bin/env node
/**
 * 免 Docker 本机一键 E2E 回归（Phase E1）：
 * 1. 自动构建前端产物（apps/console/dist，可传 --skip-build 跳过）与零 CGO Go 网关；
 * 2. 在临时隔离 data-dir 预置仿真通道（SubstationSim: SUB.CB1Closed + SUB.BusVoltage）；
 * 3. 在随机空闲端口启动网关（--dev + 固定临时 FB_DEV_PASSWORD）；
 * 4. 执行全套 Playwright E2E 规格，结束后无论成败自动回收子进程与临时目录。
 */
import { spawn, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, '..');
const skipBuild = process.argv.includes('--skip-build');
const extraArgs = process.argv.slice(2).filter((a) => a !== '--skip-build');

function findFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = typeof addr === 'object' && addr ? addr.port : 0;
      srv.close(() => resolve(port));
    });
  });
}

const isWin = process.platform === 'win32';
const pnpmArgs = (...a) => ['--config.script-shell=', ...a];

function runSyncOrExit(cmd, args, opts = {}) {
  const res = isWin
    ? spawnSync([cmd, ...args.map((a) => (/\s/.test(a) ? `"${a}"` : a))].join(' '), {
        stdio: ['ignore', 'inherit', 'inherit'],
        shell: true,
        ...opts,
      })
    : spawnSync(cmd, args, { stdio: ['ignore', 'inherit', 'inherit'], ...opts });
  if (res.status !== 0) {
    process.exit(res.status ?? 1);
  }
}

async function waitHealth(url, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(url);
      if (res.ok) return;
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 250));
  }
  throw new Error(`Gateway health check timed out: ${url}`);
}

const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'fb-e2e-'));
const dataDir = path.join(tmpDir, 'data');
fs.mkdirSync(dataDir, { recursive: true });

// 预置最小仿真通道，支撑 smoke.spec.ts 中 Bool 历史统计断言
const seedConfig = {
  schemaVersion: 2,
  channels: [
    {
      id: 'ch-sim-sub',
      name: 'SubstationSim',
      protocol: 'Modbus TCP',
      host: '127.0.0.1',
      port: 502,
      enabled: true,
      pollIntervalMs: 300,
      params: { driver: 'simulation', unitId: 1, byteOrder: 'ABCD' },
    },
  ],
  tags: [
    {
      id: 'tag-cb1',
      channelId: 'ch-sim-sub',
      name: 'SUB.CB1Closed',
      address: '00001',
      dataType: 'Bool',
      unit: '',
      scale: 1,
      offset: 0,
      description: 'Circuit Breaker 1 Closed',
    },
    {
      id: 'tag-vbus',
      channelId: 'ch-sim-sub',
      name: 'SUB.BusVoltage',
      address: '40001',
      dataType: 'Float',
      unit: 'kV',
      scale: 1,
      offset: 0,
      description: 'Bus Voltage',
    },
  ],
};
fs.writeFileSync(path.join(dataDir, 'config.json'), JSON.stringify(seedConfig, null, 2));

let gatewayProc = null;
let exitCode = 0;

try {
  if (!skipBuild) {
    console.log('\n=== [e2e:local] 1/3 Building console production dist ===');
    runSyncOrExit('pnpm', pnpmArgs('--filter', '@iotconnector/console', 'build'), { cwd: rootDir });
  }

  console.log('\n=== [e2e:local] 2/3 Building temporary zero-CGO gateway binary ===');
  const binName = process.platform === 'win32' ? 'factorybridge-e2e.exe' : 'factorybridge-e2e';
  const binPath = path.join(tmpDir, binName);
  runSyncOrExit('go', ['build', '-o', binPath, './cmd/factorybridge'], {
    cwd: path.join(rootDir, 'apps', 'gateway-go'),
    env: { ...process.env, CGO_ENABLED: '0' },
  });

  const port = await findFreePort();
  const baseUrl = `http://127.0.0.1:${port}`;
  const devPass = 'E2E-Local-Pass-9a';

  console.log(`\n=== [e2e:local] 3/3 Starting isolated gateway on ${baseUrl} ===`);
  gatewayProc = spawn(
    binPath,
    [
      'run',
      '--dev',
      '--port',
      String(port),
      '--data-dir',
      dataDir,
      '--web-dir',
      path.join(rootDir, 'apps', 'console', 'dist'),
    ],
    {
      cwd: rootDir,
      stdio: 'pipe',
      env: { ...process.env, FB_DEV_PASSWORD: devPass },
    },
  );
  gatewayProc.stderr?.on('data', (chunk) => process.stderr.write(chunk));

  await waitHealth(`${baseUrl}/api/health`, 15000);
  // 等待仿真引擎写入首轮历史样本
  await new Promise((r) => setTimeout(r, 1800));

  const pwArgs = pnpmArgs('exec', 'playwright', 'test', ...extraArgs);
  const pw = isWin
    ? spawnSync(['pnpm', ...pwArgs.map((a) => (/\s/.test(a) ? `"${a}"` : a))].join(' '), {
        cwd: rootDir,
        stdio: ['ignore', 'inherit', 'inherit'],
        shell: true,
        env: {
          ...process.env,
          E2E_BASE_URL: baseUrl,
          E2E_USER: 'dev',
          E2E_PASSWORD: devPass,
        },
      })
    : spawnSync('pnpm', pwArgs, {
        cwd: rootDir,
        stdio: ['ignore', 'inherit', 'inherit'],
        env: {
          ...process.env,
          E2E_BASE_URL: baseUrl,
          E2E_USER: 'dev',
          E2E_PASSWORD: devPass,
        },
      });
  exitCode = pw.status ?? 1;
} finally {
  if (gatewayProc && !gatewayProc.killed) {
    try {
      gatewayProc.kill();
    } catch {
      // ignore
    }
    await new Promise((r) => setTimeout(r, 400));
  }
  try {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  } catch {
    // ignore Windows locked temp cleanup best-effort
  }
}

process.exit(exitCode);

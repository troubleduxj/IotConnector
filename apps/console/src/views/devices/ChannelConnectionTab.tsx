import React, { useEffect, useState } from 'react';
import { HelpCircle, Play, Loader2, CheckCircle2, AlertTriangle, ShieldCheck, ShieldAlert, RotateCcw, Crosshair, Globe, Copy, Radio, Radar, Download } from 'lucide-react';
import { getParamSchema, type ParamField, type Protocol } from '../../shared';
import {
  discoverChannelOPCUAEndpoints,
  downloadOPCUAClientCert,
  type ChannelTestResult,
  type GatewayChannel,
  type OPCUAEndpointInfo,
} from '../../api';
import { useI18n } from '../../i18n';
import { ROLE_MIN_HINT } from '../../auth';
import { toast } from '../../components/Toast';

const RDB_DEFAULT_PORTS: Record<string, string> = {
  mysql: '3306',
  mssql: '1433',
  postgres: '5432',
  oracle: '1521',
  sqlite: '1',
};

function isHttpFieldVisible(
  field: ParamField,
  mode: string,
  method: string,
  authType: string,
  sslMode: string,
  hasCursorConfig: boolean,
): boolean {
  if (mode === 'webhook') {
    return ['mode', 'responseFormat', 'ingestToken', 'timestampPath', 'staleTimeoutSec'].includes(field.key);
  }
  switch (field.key) {
    case 'ingestToken':
    case 'writeEnabled':
    case 'writeMethod':
    case 'writeEndpoint':
    case 'writeBodyTemplate':
      return false; // 反写独立渲染在管理员受控反写卡片中
    case 'maxPages':
      return hasCursorConfig;
    case 'requestBody':
      return method === 'POST';
    case 'username':
    case 'password':
      return authType === 'basic' || authType === 'login_token';
    case 'token':
      return authType === 'bearer';
    case 'apiKey':
    case 'apiKeyIn':
    case 'apiKeyName':
      return authType === 'api_key';
    case 'loginUrl':
    case 'loginMethod':
    case 'loginBody':
    case 'loginTokenPath':
    case 'tokenHeader':
    case 'tokenPrefix':
    case 'tokenTtlSec':
      return authType === 'login_token';
    case 'tlsCaPath':
    case 'tlsServerName':
      return sslMode === 'require' || sslMode === 'verify-full';
    default:
      return true;
  }
}

function isOpcuaFieldVisible(
  field: ParamField,
  acqMode: string,
  secMode: string,
  authType: string,
  deadbandType: string,
): boolean {
  switch (field.key) {
    case 'publishInterval':
    case 'samplingInterval':
    case 'queueSize':
    case 'deadbandType':
      return acqMode !== 'poll';
    case 'deadbandValue':
      return acqMode !== 'poll' && deadbandType !== 'None';
    case 'securityPolicy':
    case 'certFile':
    case 'keyFile':
      return secMode !== 'None';
    case 'username':
    case 'password':
      return authType === 'Username';
    case 'userCertFile':
      return authType === 'Certificate';
    default:
      return true;
  }
}

function isRdbFieldVisible(field: ParamField, engine: string, mode: string, sslMode: string): boolean {
  const isSqlite = engine === 'sqlite';
  switch (field.key) {
    case 'writeEnabled':
    case 'writeSqlTemplate':
      return false; // 独立渲染在管理员受控反写卡片中
    case 'filePath':
      return isSqlite;
    case 'database':
    case 'username':
    case 'password':
    case 'sslMode':
      return !isSqlite;
    case 'tlsCaPath':
    case 'tlsServerName':
      return !isSqlite && (sslMode === 'require' || sslMode === 'verify-full');
    case 'table':
    case 'whereClause':
      return mode !== 'custom_sql';
    case 'orderByColumn':
      return mode === 'latest_row';
    case 'cursorColumn':
      return mode === 'incremental' || mode === 'custom_sql';
    case 'startFrom':
    case 'batchSize':
      return mode === 'incremental';
    case 'keyColumn':
    case 'valueColumn':
      return mode === 'key_value';
    case 'customSql':
      return mode === 'custom_sql';
    default:
      return true;
  }
}

export interface ChannelConnectionTabProps {
  draft: GatewayChannel;
  onChangeDraft: (next: GatewayChannel) => void;
  portText: string;
  onPortChange: (v: string) => void;
  pollText: string;
  onPollChange: (v: string) => void;
  status: string;
  readOnly: boolean;
  canEngineer: boolean;
  canAdmin?: boolean;
  testBusy: boolean;
  testResult: ChannelTestResult | null;
  onRunTest: () => void;
  resetCursorBusy?: boolean;
  rdbCursor?: { cursor: string; hasCursor: boolean } | null;
  onResetRdbCursor?: () => void;
  onCalibrateRdbCursor?: (targetCursor: string) => void;
}

export default function ChannelConnectionTab({
  draft,
  onChangeDraft,
  portText,
  onPortChange,
  pollText,
  onPollChange,
  status,
  readOnly,
  canEngineer,
  canAdmin = false,
  testBusy,
  testResult,
  onRunTest,
  resetCursorBusy = false,
  rdbCursor = null,
  onResetRdbCursor,
  onCalibrateRdbCursor,
}: ChannelConnectionTabProps): React.JSX.Element {
  const { t } = useI18n();
  const [cursorDraft, setCursorDraft] = useState('');
  const [opcuaDiscoverBusy, setOpcuaDiscoverBusy] = useState(false);
  const [opcuaEndpoints, setOpcuaEndpoints] = useState<OPCUAEndpointInfo[] | null>(null);
  const [opcuaDiscoverErr, setOpcuaDiscoverErr] = useState<string | null>(null);
  useEffect(() => {
    setOpcuaEndpoints(null);
    setOpcuaDiscoverErr(null);
  }, [draft.id]);
  const isRdb = draft.protocol === 'SQL / RDB';
  const isHttp = draft.protocol === 'HTTP / REST API';
  const isOpcua = draft.protocol === 'OPC UA';
  const opcuaAcqMode = String(draft.params.acquisitionMode ?? 'subscription');
  const opcuaSecMode = String(draft.params.securityMode ?? 'None');
  const opcuaAuthType = String(draft.params.authType ?? 'Anonymous');
  const opcuaDeadbandType = String(draft.params.deadbandType ?? 'None');
  const rdbEngine = String(draft.params.dbEngine ?? 'mysql');
  const rdbMode = String(draft.params.queryMode ?? 'latest_row');
  const rdbSslMode = String(draft.params.sslMode ?? 'disable');
  const isSqlite = isRdb && rdbEngine === 'sqlite';
  const httpMode = String(draft.params.mode ?? 'poll');
  const httpMethod = String(draft.params.method ?? 'GET');
  const httpAuth = String(draft.params.authType ?? 'none');
  const httpSsl = String(draft.params.sslMode ?? 'disable');
  const isHttpWebhook = isHttp && httpMode === 'webhook';
  const hostPortDimmed = isSqlite || isHttpWebhook;
  const webhookIngestUrl =
    typeof window !== 'undefined'
      ? `${window.location.origin}/api/ingest/http/${encodeURIComponent(draft.id)}`
      : `/api/ingest/http/${encodeURIComponent(draft.id)}`;
  const writeEnabled = Boolean(draft.params.writeEnabled);
  const writeSqlTemplate = String(draft.params.writeSqlTemplate ?? '');
  const httpWriteMethod = String(draft.params.writeMethod ?? 'POST');
  const httpWriteEndpoint = String(draft.params.writeEndpoint ?? '');
  const httpWriteBodyTemplate = String(draft.params.writeBodyTemplate ?? '');
  const httpHasCursorConfig =
    isHttp &&
    !isHttpWebhook &&
    (Boolean(String(draft.params.cursorPath ?? '').trim()) ||
      String(draft.params.endpoint ?? '').includes('{{cursor}}') ||
      String(draft.params.requestBody ?? '').includes('{{cursor}}'));
  const showCursorControls =
    (isRdb &&
      (rdbMode === 'incremental' || (rdbMode === 'custom_sql' && Boolean(String(draft.params.cursorColumn ?? '').trim())))) ||
    httpHasCursorConfig;

  const rawSchema = getParamSchema(draft.protocol as Protocol);
  const paramSchema = isRdb
    ? rawSchema.filter((f) => isRdbFieldVisible(f, rdbEngine, rdbMode, rdbSslMode))
    : isHttp
      ? rawSchema.filter((f) => isHttpFieldVisible(f, httpMode, httpMethod, httpAuth, httpSsl, httpHasCursorConfig))
      : isOpcua
        ? rawSchema.filter((f) => isOpcuaFieldVisible(f, opcuaAcqMode, opcuaSecMode, opcuaAuthType, opcuaDeadbandType))
        : rawSchema;

  const runOpcuaDiscover = async (): Promise<void> => {
    if (opcuaDiscoverBusy || !canEngineer) return;
    setOpcuaDiscoverBusy(true);
    setOpcuaDiscoverErr(null);
    const parsedPort = Number(portText);
    try {
      const eps = await discoverChannelOPCUAEndpoints(draft.id, {
        endpointUrl: String(draft.params.endpointUrl ?? '').trim() || undefined,
        host: draft.host,
        port: Number.isInteger(parsedPort) && parsedPort > 0 && parsedPort <= 65535 ? parsedPort : draft.port,
        params: draft.params,
      });
      setOpcuaEndpoints(eps);
    } catch (e) {
      setOpcuaDiscoverErr(e instanceof Error ? e.message : String(e));
      setOpcuaEndpoints(null);
    } finally {
      setOpcuaDiscoverBusy(false);
    }
  };

  const applyOpcuaEndpoint = (ep: OPCUAEndpointInfo): void => {
    const nextAuth =
      ep.userTokenTypes && ep.userTokenTypes.length > 0 && !ep.userTokenTypes.includes(opcuaAuthType)
        ? ep.userTokenTypes[0]
        : opcuaAuthType;
    onChangeDraft({
      ...draft,
      params: {
        ...draft.params,
        securityMode: ep.securityMode,
        securityPolicy: ep.securityPolicy,
        authType: nextAuth,
      },
    });
    toast(t('dev.opcua.endpointApplied', { mode: ep.securityMode, policy: ep.securityPolicy }));
  };

  const handleDownloadOpcuaCert = async (): Promise<void> => {
    try {
      await downloadOPCUAClientCert('der');
      toast(t('dev.opcua.certDownloaded'));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    }
  };

  const setRdbParam = (key: string, val: string | number | boolean): void => {
    onChangeDraft({ ...draft, params: { ...draft.params, [key]: val } });
  };

  const appendWritePlaceholder = (ph: string): void => {
    if (readOnly || !canAdmin) return;
    if (isHttp) {
      const sep = httpWriteBodyTemplate && !/\s$/.test(httpWriteBodyTemplate) ? ' ' : '';
      setRdbParam('writeBodyTemplate', `${httpWriteBodyTemplate}${sep}${ph}`);
      return;
    }
    const sep = writeSqlTemplate && !/\s$/.test(writeSqlTemplate) ? ' ' : '';
    setRdbParam('writeSqlTemplate', `${writeSqlTemplate}${sep}${ph}`);
  };

  return (
    <div className="p-4 md:p-6 space-y-5">
      {isRdb && (
        <div
          className={`px-3.5 py-2.5 rounded-lg border text-xs flex items-center gap-2 ${
            writeEnabled
              ? 'bg-amber-50/90 dark:bg-amber-500/15 border-amber-300 dark:border-amber-500/40 text-amber-900 dark:text-amber-200'
              : 'bg-teal-50/80 dark:bg-teal-500/10 border-teal-200 dark:border-teal-500/30 text-teal-800 dark:text-teal-300'
          }`}
        >
          {writeEnabled ? (
            <ShieldAlert className="w-4 h-4 shrink-0 text-amber-600 dark:text-amber-400" />
          ) : (
            <ShieldCheck className="w-4 h-4 shrink-0 text-teal-600 dark:text-teal-400" />
          )}
          <span>{writeEnabled ? t('dev.rdb.writeBackBanner') : t('dev.rdb.readonlyBanner')}</span>
        </div>
      )}

      {isHttp && (
        <div
          className={`px-3.5 py-2.5 rounded-lg border text-xs flex items-center gap-2 ${
            writeEnabled
              ? 'bg-amber-50/90 dark:bg-amber-500/15 border-amber-300 dark:border-amber-500/40 text-amber-900 dark:text-amber-200'
              : 'bg-sky-50/80 dark:bg-sky-500/10 border-sky-200 dark:border-sky-500/30 text-sky-800 dark:text-sky-300'
          }`}
        >
          {writeEnabled ? (
            <ShieldAlert className="w-4 h-4 shrink-0 text-amber-600 dark:text-amber-400" />
          ) : (
            <Globe className="w-4 h-4 shrink-0 text-sky-600 dark:text-sky-400" />
          )}
          <span>
            {writeEnabled ? t('dev.http.writeBackBanner') : isHttpWebhook ? t('dev.http.webhookBanner') : t('dev.http.pollBanner')}
          </span>
        </div>
      )}

      {isOpcua && (
        <div className="px-3.5 py-2.5 rounded-lg border text-xs flex items-center gap-2 bg-indigo-50/80 dark:bg-indigo-500/10 border-indigo-200 dark:border-indigo-500/30 text-indigo-800 dark:text-indigo-200">
          <Radio className="w-4 h-4 shrink-0 text-indigo-600 dark:text-indigo-400" />
          <span>{opcuaAcqMode === 'poll' ? t('dev.opcua.pollBanner') : t('dev.opcua.subBanner')}</span>
        </div>
      )}

      {isHttpWebhook && (
        <div className="rounded-lg border border-sky-200 dark:border-sky-500/35 bg-slate-50 dark:bg-slate-800/60 p-3.5 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-bold text-slate-700 dark:text-slate-200">{t('dev.http.webhookUrlLabel')}</span>
            <button
              type="button"
              onClick={() => {
                void navigator.clipboard?.writeText(webhookIngestUrl);
                toast(t('dev.http.webhookCopied'));
              }}
              className="inline-flex items-center gap-1 px-2.5 py-1 text-xs font-bold rounded border border-sky-300 dark:border-sky-500/40 bg-white dark:bg-slate-900 text-sky-700 dark:text-sky-300 hover:bg-sky-50 dark:hover:bg-sky-500/15"
            >
              <Copy className="w-3 h-3" /> POST {webhookIngestUrl}
            </button>
          </div>
          <p className="text-[11px] font-mono text-slate-500 dark:text-slate-400 break-all">
            {t('dev.http.webhookCurlHint', { url: webhookIngestUrl })}
          </p>
        </div>
      )}

      {/* 基础字段 */}
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
        <div className={hostPortDimmed ? 'opacity-60' : undefined}>
          <label htmlFor="ch-host" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
            {t('dev.field.host')}
          </label>
          <input
            id="ch-host"
            value={draft.host}
            onChange={(e) => onChangeDraft({ ...draft, host: e.target.value })}
            readOnly={readOnly}
            className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
          />
          {isSqlite && (
            <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1">{t('dev.rdb.sqliteIgnored')}</p>
          )}
          {isHttpWebhook && (
            <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1">{t('dev.http.webhookIgnored')}</p>
          )}
        </div>
        <div className={hostPortDimmed ? 'opacity-60' : undefined}>
          <label htmlFor="ch-port" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
            {t('dev.common.port')}
          </label>
          <input
            id="ch-port"
            type="text"
            inputMode="numeric"
            value={portText}
            onChange={(e) => onPortChange(e.target.value)}
            readOnly={readOnly}
            className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono tabular-nums focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
          />
        </div>
        <div>
          <label htmlFor="ch-poll" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
            {t('dev.field.pollInterval')}
          </label>
          <input
            id="ch-poll"
            type="text"
            inputMode="numeric"
            value={pollText}
            onChange={(e) => onPollChange(e.target.value)}
            readOnly={readOnly}
            className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono tabular-nums focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
          />
        </div>
        <div>
          <span className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">{t('dev.field.runState')}</span>
          <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/70 border border-slate-200 dark:border-slate-700 rounded-md text-sm font-mono text-slate-600 dark:text-slate-300">
            {status}
          </div>
        </div>
      </div>

      {/* 协议专属参数（schema 动态渲染） */}
      <div className="pt-2 border-t border-slate-100 dark:border-slate-800">
        <div className="flex flex-wrap items-center justify-between gap-2 mb-3">
          <h4 className="text-xs font-bold text-slate-500 dark:text-slate-400 tracking-wider">
            {t('dev.driverOptions', { protocol: draft.protocol })}
          </h4>
          <div className="flex items-center gap-2 flex-wrap">
            {isOpcua && !readOnly && (
              <>
                <button
                  type="button"
                  onClick={() => void runOpcuaDiscover()}
                  disabled={opcuaDiscoverBusy || !canEngineer}
                  title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                  className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-bold text-indigo-700 dark:text-indigo-300 bg-indigo-50 dark:bg-indigo-500/15 border border-indigo-300 dark:border-indigo-500/40 rounded-md hover:bg-indigo-100 dark:hover:bg-indigo-500/25 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
                >
                  {opcuaDiscoverBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Radar className="w-3.5 h-3.5" />}
                  {opcuaDiscoverBusy ? t('dev.opcua.discovering') : t('dev.opcua.discoverEndpoints')}
                </button>
                {(opcuaSecMode !== 'None' || opcuaAuthType === 'Certificate') && (
                  <button
                    type="button"
                    onClick={() => void handleDownloadOpcuaCert()}
                    disabled={!canEngineer}
                    title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                    className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-bold text-slate-700 dark:text-slate-200 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
                  >
                    <Download className="w-3.5 h-3.5 text-indigo-500" />
                    {t('dev.opcua.downloadCert')}
                  </button>
                )}
              </>
            )}
            {showCursorControls && !readOnly && onResetRdbCursor && (
              <button
                type="button"
                onClick={onResetRdbCursor}
                disabled={resetCursorBusy || !canAdmin}
                title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
                className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-bold text-amber-700 dark:text-amber-300 bg-amber-50 dark:bg-amber-500/15 border border-amber-300 dark:border-amber-500/40 rounded-md hover:bg-amber-100 dark:hover:bg-amber-500/25 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
              >
                {resetCursorBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RotateCcw className="w-3.5 h-3.5" />}
                {t('dev.rdb.resetCursor')}
              </button>
            )}
            <button
              type="button"
              onClick={onRunTest}
              disabled={testBusy || !canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-bold text-slate-700 dark:text-slate-200 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
            >
              {testBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin text-indigo-600" /> : <Play className="w-3.5 h-3.5 text-emerald-600" />}
              {testBusy ? t('dev.connTest.testing') : t('dev.connTest.run')}
            </button>
          </div>
        </div>

        {isOpcua && opcuaDiscoverErr && (
          <div className="mb-4 px-3.5 py-2.5 rounded-lg border border-rose-300 dark:border-rose-500/40 bg-rose-50 dark:bg-rose-500/15 text-xs text-rose-700 dark:text-rose-300 flex items-center gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0" />
            <span className="break-all">{opcuaDiscoverErr}</span>
          </div>
        )}

        {isOpcua && opcuaEndpoints && opcuaEndpoints.length > 0 && (
          <div className="mb-4 p-3 rounded-lg bg-slate-50 dark:bg-slate-800/70 border border-indigo-200 dark:border-indigo-500/35 space-y-2">
            <div className="text-xs font-bold text-indigo-800 dark:text-indigo-200">
              {t('dev.opcua.endpointsTitle')}
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              {opcuaEndpoints.map((ep, idx) => (
                <button
                  key={`${ep.securityMode}-${ep.securityPolicy}-${idx}`}
                  type="button"
                  onClick={() => applyOpcuaEndpoint(ep)}
                  className="text-left p-2.5 rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 hover:border-indigo-400 dark:hover:border-indigo-500 hover:bg-indigo-50/40 dark:hover:bg-indigo-500/10 transition-colors"
                >
                  <div className="flex items-center justify-between gap-2 text-xs font-bold text-slate-800 dark:text-slate-100">
                    <span>{ep.securityMode} / {ep.securityPolicy}</span>
                    <span className="text-[10px] font-mono px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300">
                      Lv.{ep.securityLevel}
                    </span>
                  </div>
                  <div className="text-[11px] font-mono text-slate-500 dark:text-slate-400 truncate mt-0.5">
                    {ep.serverName ? `${ep.serverName} · ` : ''}{(ep.userTokenTypes ?? []).join(', ') || 'Anonymous'}
                  </div>
                </button>
              ))}
            </div>
          </div>
        )}

        {showCursorControls && (
          <div className="mb-4 px-3.5 py-2.5 rounded-lg bg-slate-50 dark:bg-slate-800/60 border border-slate-200 dark:border-slate-700 flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-2 text-xs">
              <span className="font-semibold text-slate-600 dark:text-slate-300">{t('dev.rdb.currentCursor')}:</span>
              <span className="px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-700 font-mono font-bold text-teal-700 dark:text-teal-300">
                {rdbCursor?.hasCursor ? rdbCursor.cursor : t('dev.rdb.cursorNone')}
              </span>
            </div>
            {!readOnly && onCalibrateRdbCursor && (
              <div className="flex items-center gap-2">
                <input
                  type="text"
                  value={cursorDraft}
                  onChange={(e) => setCursorDraft(e.target.value)}
                  disabled={!canAdmin || resetCursorBusy}
                  placeholder={rdbCursor?.hasCursor ? rdbCursor.cursor : 'e.g. 100'}
                  aria-label={t('dev.rdb.calibrateCursor')}
                  className="w-36 px-2.5 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded text-xs font-mono focus:outline-none focus:border-teal-500 disabled:opacity-40"
                />
                <button
                  type="button"
                  disabled={!canAdmin || resetCursorBusy || !cursorDraft.trim()}
                  title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
                  onClick={() => {
                    onCalibrateRdbCursor(cursorDraft.trim());
                    setCursorDraft('');
                  }}
                  className="inline-flex items-center gap-1 px-2.5 py-1 text-xs font-bold text-teal-700 dark:text-teal-300 bg-teal-50 dark:bg-teal-500/15 border border-teal-300 dark:border-teal-500/40 rounded hover:bg-teal-100 dark:hover:bg-teal-500/25 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
                >
                  <Crosshair className="w-3 h-3" />
                  {t('dev.rdb.calibrateCursor')}
                </button>
              </div>
            )}
          </div>
        )}
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
          {paramSchema.map((field) => {
            const value = draft.params[field.key];
            const fieldId = `ch-param-${field.key}`;
            const isFullWidth =
              (isRdb && (field.key === 'customSql' || field.key === 'filePath')) ||
              (isHttp && (field.key === 'requestBody' || field.key === 'loginBody' || field.key === 'headersJson' || field.key === 'baseUrl')) ||
              (isOpcua && field.key === 'endpointUrl');
            const set = (v: string | number | boolean): void => {
              const nextParams: Record<string, string | number | boolean> = { ...draft.params, [field.key]: v };
              if (isOpcua && field.key === 'securityMode' && typeof v === 'string') {
                if (v === 'None') {
                  nextParams.securityPolicy = 'None';
                } else if (String(nextParams.securityPolicy ?? 'None') === 'None') {
                  nextParams.securityPolicy = 'Basic256Sha256';
                }
              }
              onChangeDraft({ ...draft, params: nextParams });
              if (isRdb && field.key === 'dbEngine' && typeof v === 'string' && RDB_DEFAULT_PORTS[v]) {
                onPortChange(RDB_DEFAULT_PORTS[v]);
              }
              if (isHttp && field.key === 'scheme' && typeof v === 'string') {
                onPortChange(v === 'https' ? '443' : '80');
              }
            };
            return (
              <div key={field.key} className={isFullWidth ? 'sm:col-span-2 lg:col-span-3' : undefined}>
                <label htmlFor={fieldId} className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                  {field.label}
                </label>
                {field.type === 'select' ? (
                  <select
                    id={fieldId}
                    value={String(value ?? field.default)}
                    onChange={(e) => set(e.target.value)}
                    disabled={readOnly}
                    className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm font-medium bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                  >
                    {field.options?.map((o) => (
                      <option key={o.value} value={o.value}>{o.label}</option>
                    ))}
                  </select>
                ) : field.type === 'boolean' ? (
                  <button
                    id={fieldId}
                    type="button"
                    onClick={() => set(!value)}
                    disabled={readOnly}
                    className={`px-3 py-2 w-full rounded-md text-xs font-bold border ${
                      value
                        ? 'bg-emerald-50 text-emerald-700 border-emerald-300 dark:bg-emerald-500/15 dark:text-emerald-300 dark:border-emerald-500/40'
                        : 'bg-slate-50 text-slate-600 border-slate-200 dark:bg-slate-800 dark:text-slate-400 dark:border-slate-700'
                    }`}
                  >
                    {value ? t('dev.common.yes') : t('dev.common.no')}
                  </button>
                ) : field.type === 'password' ? (
                  <input
                    id={fieldId}
                    type="password"
                    value={String(value ?? '')}
                    placeholder={draft.params[`${field.key}Set`] === true ? '••••••（已保存，留空不变）' : ''}
                    onChange={(e) => set(e.target.value)}
                    readOnly={readOnly}
                    className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                  />
                ) : (isRdb && field.key === 'customSql') || (isHttp && (field.key === 'requestBody' || field.key === 'loginBody')) ? (
                  <textarea
                    id={fieldId}
                    rows={isRdb ? 4 : 3}
                    value={value === undefined || value === null ? '' : String(value)}
                    placeholder={
                      isRdb
                        ? 'SELECT id, temperature, pressure, update_time FROM aoi_results WHERE id > {{cursor}} ORDER BY id ASC LIMIT 50'
                        : field.key === 'loginBody'
                          ? '{"username":"{{username}}","password":"{{password}}"}'
                          : '{"deviceId":"CNC-01"}'
                    }
                    onChange={(e) => set(e.target.value)}
                    readOnly={readOnly}
                    className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono leading-relaxed focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                  />
                ) : (
                  <input
                    id={fieldId}
                    type={field.type === 'number' ? 'number' : 'text'}
                    value={value === undefined || value === null ? '' : String(value)}
                    placeholder={field.key === 'filePath' ? 'C:/data/equipment_aoi.db 或 /mnt/aoi/device.db' : undefined}
                    min={field.min}
                    max={field.max}
                    step={field.step}
                    onChange={(e) => {
                      if (field.type === 'number') {
                        set(e.target.value === '' ? '' : Number(e.target.value));
                      } else {
                        set(e.target.value);
                      }
                    }}
                    readOnly={readOnly}
                    className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                  />
                )}
                {field.help && (
                  <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1 flex items-center gap-1">
                    <HelpCircle className="w-3 h-3 shrink-0" /> {field.help}
                  </p>
                )}
              </div>
            );
          })}
        </div>

        {/* Phase R2: 受控参数化反写（默认关闭，仅管理员可授权） */}
        {isRdb && (
          <div
            className={`mt-5 rounded-lg border p-4 space-y-3 ${
              writeEnabled
                ? 'border-amber-300 dark:border-amber-500/40 bg-amber-50/40 dark:bg-amber-500/5'
                : 'border-slate-200 dark:border-slate-800 bg-slate-50/50 dark:bg-slate-800/30'
            }`}
          >
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div className="min-w-0">
                <div className="text-xs font-bold text-slate-800 dark:text-slate-100 flex items-center gap-1.5">
                  <ShieldAlert className={`w-3.5 h-3.5 ${writeEnabled ? 'text-amber-600 dark:text-amber-400' : 'text-slate-400'}`} />
                  {t('dev.rdb.writeSectionTitle')}
                </div>
                <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1">{t('dev.rdb.writeSectionDesc')}</p>
              </div>
              <button
                id="ch-param-writeEnabled"
                type="button"
                disabled={readOnly || !canAdmin}
                title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
                onClick={() => setRdbParam('writeEnabled', !writeEnabled)}
                className={`px-3 py-1.5 rounded-md text-xs font-bold border transition-colors shrink-0 disabled:opacity-45 disabled:cursor-not-allowed ${
                  writeEnabled
                    ? 'bg-amber-100 text-amber-800 border-amber-400 dark:bg-amber-500/20 dark:text-amber-200 dark:border-amber-500/50'
                    : 'bg-white text-slate-600 border-slate-300 dark:bg-slate-800 dark:text-slate-300 dark:border-slate-700'
                }`}
              >
                {writeEnabled ? t('dev.rdb.writeToggleOn') : t('dev.rdb.writeToggleOff')}
              </button>
            </div>

            {!canAdmin && (
              <p className="text-[11px] text-slate-500 dark:text-slate-400">{t('dev.rdb.writeAdminOnlyHint')}</p>
            )}

            {writeEnabled && (
              <div className="space-y-2 pt-1">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <label htmlFor="ch-param-writeSqlTemplate" className="text-xs font-semibold text-slate-700 dark:text-slate-200">
                    {t('dev.rdb.writeTemplateLabel')}
                  </label>
                  {canAdmin && !readOnly && (
                    <div className="flex items-center gap-1.5 flex-wrap">
                      <button
                        type="button"
                        onClick={() =>
                          setRdbParam(
                            'writeSqlTemplate',
                            `UPDATE ${String(draft.params.table || 'device_status')} SET temperature = {{value}} WHERE id = 1`,
                          )
                        }
                        className="px-2 py-0.5 text-[11px] font-medium rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-700"
                      >
                        {t('dev.rdb.writePresetUpdate')}
                      </button>
                      <button
                        type="button"
                        onClick={() =>
                          setRdbParam(
                            'writeSqlTemplate',
                            `INSERT INTO cmd_queue (tag_name, tag_key, target_val, created_at) VALUES ({{tag}}, {{address}}, {{value}}, {{ts}})`,
                          )
                        }
                        className="px-2 py-0.5 text-[11px] font-medium rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-700"
                      >
                        {t('dev.rdb.writePresetInsert')}
                      </button>
                    </div>
                  )}
                </div>
                <textarea
                  id="ch-param-writeSqlTemplate"
                  rows={3}
                  value={writeSqlTemplate}
                  onChange={(e) => setRdbParam('writeSqlTemplate', e.target.value)}
                  readOnly={readOnly || !canAdmin}
                  placeholder="UPDATE setpoints SET target_value = {{value}}, updated_at = {{ts}} WHERE tag_key = {{address}}"
                  className="w-full px-3 py-2 border border-amber-300 dark:border-amber-500/40 bg-white dark:bg-slate-950 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono leading-relaxed focus:outline-none focus:ring-2 focus:ring-amber-500/20 focus:border-amber-500"
                />
                <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-slate-500 dark:text-slate-400">
                  <span>{t('dev.rdb.writePlaceholdersHint')}</span>
                  {['{{value}}', '{{tag}}', '{{address}}', '{{ts}}'].map((ph) => (
                    <button
                      key={ph}
                      type="button"
                      disabled={readOnly || !canAdmin}
                      onClick={() => appendWritePlaceholder(ph)}
                      className="px-1.5 py-0.5 rounded font-mono bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 text-teal-700 dark:text-teal-300 hover:bg-teal-50 dark:hover:bg-teal-500/15 disabled:opacity-40"
                    >
                      {ph}
                    </button>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}

        {/* Phase W2: HTTP 受控参数化反写（默认关闭，仅管理员可授权） */}
        {isHttp && !isHttpWebhook && (
          <div
            className={`mt-5 rounded-lg border p-4 space-y-3 ${
              writeEnabled
                ? 'border-amber-300 dark:border-amber-500/40 bg-amber-50/40 dark:bg-amber-500/5'
                : 'border-slate-200 dark:border-slate-800 bg-slate-50/50 dark:bg-slate-800/30'
            }`}
          >
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div className="min-w-0">
                <div className="text-xs font-bold text-slate-800 dark:text-slate-100 flex items-center gap-1.5">
                  <ShieldAlert className={`w-3.5 h-3.5 ${writeEnabled ? 'text-amber-600 dark:text-amber-400' : 'text-slate-400'}`} />
                  {t('dev.http.writeSectionTitle')}
                </div>
                <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1">{t('dev.http.writeSectionDesc')}</p>
              </div>
              <button
                id="ch-param-writeEnabled"
                type="button"
                disabled={readOnly || !canAdmin}
                title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
                onClick={() => setRdbParam('writeEnabled', !writeEnabled)}
                className={`px-3 py-1.5 rounded-md text-xs font-bold border transition-colors shrink-0 disabled:opacity-45 disabled:cursor-not-allowed ${
                  writeEnabled
                    ? 'bg-amber-100 text-amber-800 border-amber-400 dark:bg-amber-500/20 dark:text-amber-200 dark:border-amber-500/50'
                    : 'bg-white text-slate-600 border-slate-300 dark:bg-slate-800 dark:text-slate-300 dark:border-slate-700'
                }`}
              >
                {writeEnabled ? t('dev.rdb.writeToggleOn') : t('dev.rdb.writeToggleOff')}
              </button>
            </div>

            {!canAdmin && (
              <p className="text-[11px] text-slate-500 dark:text-slate-400">{t('dev.http.writeAdminOnlyHint')}</p>
            )}

            {writeEnabled && (
              <div className="space-y-3 pt-1">
                <div className="grid grid-cols-1 sm:grid-cols-4 gap-3">
                  <div>
                    <label htmlFor="ch-param-writeMethod" className="block text-xs font-semibold text-slate-700 dark:text-slate-200 mb-1">
                      {t('dev.http.writeMethodLabel')}
                    </label>
                    <select
                      id="ch-param-writeMethod"
                      value={httpWriteMethod}
                      disabled={readOnly || !canAdmin}
                      onChange={(e) => setRdbParam('writeMethod', e.target.value)}
                      className="w-full px-3 py-2 border border-amber-300 dark:border-amber-500/40 rounded-md text-sm font-medium bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100"
                    >
                      <option value="POST">POST</option>
                      <option value="PUT">PUT</option>
                      <option value="PATCH">PATCH</option>
                    </select>
                  </div>
                  <div className="sm:col-span-3">
                    <label htmlFor="ch-param-writeEndpoint" className="block text-xs font-semibold text-slate-700 dark:text-slate-200 mb-1">
                      {t('dev.http.writeEndpointLabel')}
                    </label>
                    <input
                      id="ch-param-writeEndpoint"
                      type="text"
                      value={httpWriteEndpoint}
                      readOnly={readOnly || !canAdmin}
                      placeholder="/api/setpoints"
                      onChange={(e) => setRdbParam('writeEndpoint', e.target.value)}
                      className="w-full px-3 py-2 border border-amber-300 dark:border-amber-500/40 bg-white dark:bg-slate-950 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-amber-500/20 focus:border-amber-500"
                    />
                  </div>
                </div>

                <div className="space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <label htmlFor="ch-param-writeBodyTemplate" className="text-xs font-semibold text-slate-700 dark:text-slate-200">
                      {t('dev.http.writeBodyLabel')}
                    </label>
                    {canAdmin && !readOnly && (
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <button
                          type="button"
                          onClick={() => {
                            onChangeDraft({
                              ...draft,
                              params: {
                                ...draft.params,
                                writeMethod: 'PUT',
                                writeEndpoint: httpWriteEndpoint || '/api/setpoint',
                                writeBodyTemplate: '{"tag":{{tag}},"address":{{address}},"value":{{value}},"ts":{{ts}}}',
                              },
                            });
                          }}
                          className="px-2 py-0.5 text-[11px] font-medium rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-700"
                        >
                          {t('dev.http.writePresetPut')}
                        </button>
                        <button
                          type="button"
                          onClick={() => {
                            onChangeDraft({
                              ...draft,
                              params: {
                                ...draft.params,
                                writeMethod: 'POST',
                                writeEndpoint: httpWriteEndpoint || '/api/command',
                                writeBodyTemplate: '{"command":{{address}},"value":{{value}},"updatedAt":{{ts}}}',
                              },
                            });
                          }}
                          className="px-2 py-0.5 text-[11px] font-medium rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-700"
                        >
                          {t('dev.http.writePresetPost')}
                        </button>
                      </div>
                    )}
                  </div>
                  <textarea
                    id="ch-param-writeBodyTemplate"
                    rows={3}
                    value={httpWriteBodyTemplate}
                    onChange={(e) => setRdbParam('writeBodyTemplate', e.target.value)}
                    readOnly={readOnly || !canAdmin}
                    placeholder='{"tag":{{tag}},"address":{{address}},"value":{{value}}}'
                    className="w-full px-3 py-2 border border-amber-300 dark:border-amber-500/40 bg-white dark:bg-slate-950 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono leading-relaxed focus:outline-none focus:ring-2 focus:ring-amber-500/20 focus:border-amber-500"
                  />
                  <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-slate-500 dark:text-slate-400">
                    <span>{t('dev.rdb.writePlaceholdersHint')}</span>
                    {['{{value}}', '{{tag}}', '{{address}}', '{{ts}}'].map((ph) => (
                      <button
                        key={ph}
                        type="button"
                        disabled={readOnly || !canAdmin}
                        onClick={() => appendWritePlaceholder(ph)}
                        className="px-1.5 py-0.5 rounded font-mono bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 text-sky-700 dark:text-sky-300 hover:bg-sky-50 dark:hover:bg-sky-500/15 disabled:opacity-40"
                      >
                        {ph}
                      </button>
                    ))}
                  </div>
                </div>
              </div>
            )}
          </div>
        )}
      </div>

      {testResult && (
        <div
          className={`rounded-lg border text-xs overflow-hidden ${
            testResult.ok
              ? 'bg-emerald-50 border-emerald-200 dark:bg-emerald-500/10 dark:border-emerald-500/35'
              : 'bg-rose-50 border-rose-200 dark:bg-rose-500/10 dark:border-rose-500/35'
          }`}
        >
          <div className={`px-4 py-2 font-bold flex items-center gap-2 ${testResult.ok ? 'text-emerald-800 dark:text-emerald-300' : 'text-rose-800 dark:text-rose-300'}`}>
            {testResult.ok ? <CheckCircle2 className="w-4 h-4" /> : <AlertTriangle className="w-4 h-4" />}
            {testResult.ok ? t('dev.connTest.resultOk') : t('dev.connTest.resultFail')}
          </div>
          <div className="divide-y divide-white/60 dark:divide-slate-800">
            {testResult.steps.map((step, i) => (
              <div key={i} className="px-4 py-1.5 flex items-center gap-2 font-mono text-[11px]">
                <span className={step.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-rose-600 dark:text-rose-400'}>{step.ok ? '✓' : '✗'}</span>
                <span className="font-bold text-slate-700 dark:text-slate-200 w-44 shrink-0">{step.label}</span>
                <span className="text-slate-600 dark:text-slate-400 truncate">{step.detail ?? ''}</span>
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

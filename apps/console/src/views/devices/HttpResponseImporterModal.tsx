import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Globe, Play, Loader2, AlertTriangle, CheckCircle2, Sparkles } from 'lucide-react';
import {
  createTagsBatch,
  probeChannelHTTP,
  type GatewayChannel,
  type GatewayTag,
  type HTTPProbeField,
  type HTTPProbeResult,
} from '../../api';
import { Modal, Button, Badge } from '../../components/ui';
import { TAG_DATA_TYPES } from '../../utils/csv';
import { useI18n } from '../../i18n';

export interface HttpResponseImporterModalProps {
  open: boolean;
  onClose: () => void;
  channel: GatewayChannel;
  draft: GatewayChannel;
  portText: string;
  existingTags: GatewayTag[];
  onImported: (importedCount: number) => Promise<void>;
}

interface ProbeSelectionRow {
  field: HTTPProbeField;
  address: string;
  selected: boolean;
  tagName: string;
  dataType: string;
  alreadyMapped: boolean;
}

function buildTagSuffixFromPath(path: string): string {
  const cleaned = path
    .replace(/^\$\.?/, '')
    .replace(/^xml:/i, '')
    .replace(/\[([^=\]]+)=([^\]]+)\]/g, '_$2')
    .replace(/\[['"]?([^'"\]]+)['"]?\]/g, '_$1')
    .replace(/[^A-Za-z0-9_]+/g, '_')
    .replace(/^_+|_+$/g, '');
  return cleaned || 'value';
}

export default function HttpResponseImporterModal({
  open,
  onClose,
  channel,
  draft,
  portText,
  existingTags,
  onImported,
}: HttpResponseImporterModalProps): React.JSX.Element {
  const { t } = useI18n();
  const defaultEndpoint = String(draft.params.endpoint ?? '/api/status').trim() || '/';
  const [endpointInput, setEndpointInput] = useState(defaultEndpoint);
  const [probing, setProbing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [probeResult, setProbeResult] = useState<HTTPProbeResult | null>(null);
  const [rows, setRows] = useState<ProbeSelectionRow[]>([]);
  const [importing, setImporting] = useState(false);
  const [importSummary, setImportSummary] = useState<{ ok: number; fail: number; errors: string[] } | null>(null);
  const wasOpenRef = useRef(false);

  const existingByName = useMemo(() => new Set(existingTags.map((tg) => tg.name.toLowerCase())), [existingTags]);
  const existingByAddr = useMemo(() => new Set(existingTags.map((tg) => tg.address.trim().toLowerCase())), [existingTags]);

  const runProbe = useCallback(
    async (targetEndpoint: string): Promise<void> => {
      setProbing(true);
      setError(null);
      setImportSummary(null);
      const parsedPort = Number(portText);
      const trimmedEp = targetEndpoint.trim();
      try {
        const res = await probeChannelHTTP(channel.id, {
          endpoint: trimmedEp || undefined,
          host: draft.host,
          port: Number.isInteger(parsedPort) && parsedPort > 0 && parsedPort <= 65535 ? parsedPort : channel.port,
          params: draft.params,
        });
        setProbeResult(res);
        const isOverrideEndpoint = Boolean(trimmedEp) && trimmedEp !== defaultEndpoint;
        const usedNames = new Set<string>(existingByName);
        setRows(
          (res.fields ?? []).map((field) => {
            const addr = isOverrideEndpoint ? `${trimmedEp}#${field.suggestedAddress}` : field.suggestedAddress;
            const baseName = `${channel.name}.${buildTagSuffixFromPath(field.path)}`;
            let tagName = baseName;
            let seq = 2;
            while (usedNames.has(tagName.toLowerCase())) {
              tagName = `${baseName}_${seq}`;
              seq += 1;
            }
            const alreadyMapped =
              existingByName.has(baseName.toLowerCase()) ||
              existingByAddr.has(addr.toLowerCase()) ||
              existingByAddr.has(field.suggestedAddress.toLowerCase());
            if (!alreadyMapped) {
              usedNames.add(tagName.toLowerCase());
            }
            const dt = TAG_DATA_TYPES.includes(field.suggestedDataType as (typeof TAG_DATA_TYPES)[number])
              ? field.suggestedDataType
              : 'Float';
            const lowerPath = field.path.toLowerCase();
            const isTimestampLike = lowerPath.endsWith('timestamp') || lowerPath.endsWith('.ts') || lowerPath === '$.ts';
            return {
              field,
              address: addr,
              selected: !alreadyMapped && !isTimestampLike,
              tagName,
              dataType: dt,
              alreadyMapped,
            };
          }),
        );
      } catch (e) {
        setError(e instanceof Error ? e.message : String(e));
        setProbeResult(null);
        setRows([]);
      } finally {
        setProbing(false);
      }
    },
    [channel.id, channel.name, channel.port, defaultEndpoint, draft.host, draft.params, existingByAddr, existingByName, portText],
  );

  useEffect(() => {
    if (open && !wasOpenRef.current) {
      setEndpointInput(defaultEndpoint);
      if (String(draft.params.mode ?? 'poll') !== 'webhook') {
        void runProbe(defaultEndpoint);
      } else {
        setProbeResult(null);
        setRows([]);
        setError(null);
      }
    }
    wasOpenRef.current = open;
  }, [open, defaultEndpoint, draft.params.mode, runProbe]);

  const selectedRows = useMemo(() => rows.filter((r) => r.selected && r.tagName.trim()), [rows]);

  const toggleAll = (checked: boolean): void => {
    setRows((prev) => prev.map((r) => (r.alreadyMapped ? r : { ...r, selected: checked })));
  };

  const executeImport = async (): Promise<void> => {
    if (selectedRows.length === 0 || importing) return;
    setImporting(true);
    setImportSummary(null);
    try {
      const res = await createTagsBatch({
        channelId: channel.id,
        skipDuplicates: true,
        tags: selectedRows.map((item) => ({
          channelId: channel.id,
          name: item.tagName.trim(),
          address: item.address,
          dataType: item.dataType,
          unit: '',
          scale: 1,
          offset: 0,
          description: `HTTP ${item.field.path}`,
        })),
      });
      setImportSummary({ ok: res.createdCount, fail: 0, errors: [] });
      if (res.createdCount > 0) {
        await onImported(res.createdCount);
        onClose();
      }
    } catch (e) {
      setImportSummary({ ok: 0, fail: selectedRows.length, errors: [e instanceof Error ? e.message : String(e)] });
    } finally {
      setImporting(false);
    }
  };

  const handleClose = (): void => {
    if (importing) return;
    onClose();
  };

  return (
    <Modal
      open={open}
      onClose={handleClose}
      title={
        <span className="inline-flex items-center gap-2">
          <Globe className="w-4 h-4 text-sky-600 dark:text-sky-400" />
          {t('dev.http.importerTitle')} · {channel.name}
          {probeResult && (
            <Badge tone={probeResult.statusCode >= 200 && probeResult.statusCode < 300 ? 'good' : 'bad'}>
              HTTP {probeResult.statusCode} · {probeResult.durationMs}ms
            </Badge>
          )}
        </span>
      }
      subtitle={t('dev.http.importerSubtitle')}
      maxWidthClass="max-w-5xl"
      footer={
        <div className="w-full flex items-center justify-end gap-2">
          <Button variant="secondary" size="sm" onClick={handleClose} disabled={importing}>
            {t('dev.common.cancel')}
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={importing}
            disabled={selectedRows.length === 0 || importing}
            icon={<Sparkles className="w-3.5 h-3.5" />}
            onClick={() => void executeImport()}
          >
            {t('dev.http.importAction', { n: selectedRows.length })}
          </Button>
        </div>
      }
    >
      <div className="space-y-4">
        {/* 试探路径输入条 */}
        <div className="flex flex-wrap items-center gap-2">
          <input
            type="text"
            value={endpointInput}
            onChange={(e) => setEndpointInput(e.target.value)}
            placeholder={t('dev.http.probeEndpointPlaceholder')}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !probing) void runProbe(endpointInput);
            }}
            className="flex-1 min-w-[220px] px-3 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono focus:outline-none focus:ring-2 focus:ring-sky-500/20 focus:border-sky-500"
          />
          <Button
            variant="secondary"
            size="sm"
            loading={probing}
            icon={<Play className="w-3.5 h-3.5 text-emerald-600" />}
            onClick={() => void runProbe(endpointInput)}
          >
            {t('dev.http.probeRun')}
          </Button>
        </div>

        {error && (
          <div className="px-3.5 py-2.5 rounded-lg bg-rose-50 dark:bg-rose-500/15 border border-rose-200 dark:border-rose-500/35 text-xs text-rose-700 dark:text-rose-300 flex items-start gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <span className="break-all">{error}</span>
          </div>
        )}

        {importSummary && (
          <div
            className={`px-3.5 py-2.5 rounded-lg border text-xs ${
              importSummary.fail === 0
                ? 'bg-emerald-50 dark:bg-emerald-500/15 border-emerald-200 dark:border-emerald-500/35 text-emerald-700 dark:text-emerald-300'
                : 'bg-amber-50 dark:bg-amber-500/15 border-amber-200 dark:border-amber-500/35 text-amber-800 dark:text-amber-300'
            }`}
          >
            <div className="font-bold flex items-center gap-1.5">
              <CheckCircle2 className="w-4 h-4 shrink-0" />
              {importSummary.fail === 0
                ? t('dev.http.importDone', { n: importSummary.ok })
                : t('dev.http.importPartial', { ok: importSummary.ok, fail: importSummary.fail })}
            </div>
          </div>
        )}

        {probing ? (
          <div className="border border-slate-200 dark:border-slate-800 rounded-lg p-12 flex flex-col items-center justify-center gap-2 text-xs text-slate-500 dark:text-slate-400">
            <Loader2 className="w-5 h-5 animate-spin text-sky-600" />
            <span>{t('dev.http.probing')}</span>
          </div>
        ) : probeResult ? (
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 min-h-[360px]">
            {/* 左侧：响应原文预览 */}
            <div className="lg:col-span-5 border border-slate-200 dark:border-slate-800 rounded-lg overflow-hidden flex flex-col bg-slate-900">
              <div className="px-3 py-2 bg-slate-800 border-b border-slate-700 flex items-center justify-between gap-2 text-[11px] font-mono text-slate-300">
                <span className="font-bold">{t('dev.http.rawPreviewTitle')}</span>
                <span className="truncate opacity-75" title={probeResult.url}>
                  {probeResult.method} {probeResult.url}
                </span>
              </div>
              <pre className="p-3 text-[11px] font-mono text-cyan-200 leading-relaxed overflow-auto max-h-[420px] whitespace-pre-wrap break-all flex-1">
                {probeResult.rawPreview}
              </pre>
            </div>

            {/* 右侧：自动发现的扁平字段清单 */}
            <div className="lg:col-span-7 border border-slate-200 dark:border-slate-800 rounded-lg overflow-hidden flex flex-col">
              <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/70 border-b border-slate-200 dark:border-slate-800 flex items-center justify-between gap-2">
                <span className="text-xs font-bold text-slate-700 dark:text-slate-200">
                  {t('dev.http.fieldsTitle', { selected: selectedRows.length, total: rows.length })}
                </span>
                <div className="flex items-center gap-2 text-[11px]">
                  <button
                    type="button"
                    onClick={() => toggleAll(true)}
                    className="text-indigo-600 dark:text-indigo-400 hover:underline font-medium"
                  >
                    {t('dev.rdb.selectAll')}
                  </button>
                  <span className="text-slate-300 dark:text-slate-600">|</span>
                  <button
                    type="button"
                    onClick={() => toggleAll(false)}
                    className="text-slate-500 dark:text-slate-400 hover:underline font-medium"
                  >
                    {t('dev.rdb.clearSelection')}
                  </button>
                </div>
              </div>
              {rows.length === 0 ? (
                <div className="p-8 text-center text-xs text-slate-500 dark:text-slate-400 flex-1 flex items-center justify-center">
                  {t('dev.http.noFields')}
                </div>
              ) : (
                <div className="overflow-x-auto max-h-[420px] overflow-y-auto flex-1">
                  <table className="w-full text-left text-xs">
                    <thead className="sticky top-0 bg-slate-50 dark:bg-slate-800 text-slate-500 dark:text-slate-400 text-[11px] font-bold border-b border-slate-200 dark:border-slate-700">
                      <tr>
                        <th className="px-2.5 py-2 w-8" />
                        <th className="px-2.5 py-2">{t('dev.http.fieldPath')}</th>
                        <th className="px-2.5 py-2">{t('dev.rdb.tagName')}</th>
                        <th className="px-2.5 py-2 w-24">{t('dev.rdb.dataType')}</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                      {rows.map((row, idx) => (
                        <tr
                          key={row.address}
                          className={row.alreadyMapped ? 'opacity-60 bg-slate-50/50 dark:bg-slate-900/40' : 'hover:bg-slate-50/80 dark:hover:bg-slate-800/40'}
                        >
                          <td className="px-2.5 py-2">
                            <input
                              type="checkbox"
                              checked={row.selected}
                              disabled={row.alreadyMapped}
                              aria-label={row.address}
                              onChange={(e) => {
                                const checked = e.target.checked;
                                setRows((prev) => prev.map((it, i) => (i === idx ? { ...it, selected: checked } : it)));
                              }}
                              className="rounded border-slate-300 dark:border-slate-600 text-sky-600 focus:ring-sky-500"
                            />
                          </td>
                          <td className="px-2.5 py-2 font-mono">
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <span className="font-bold text-sky-700 dark:text-sky-300 break-all">{row.address}</span>
                              {row.alreadyMapped && <Badge tone="good">{t('dev.rdb.alreadyMapped')}</Badge>}
                            </div>
                            <div className="text-[11px] text-slate-500 dark:text-slate-400 mt-0.5 truncate max-w-[220px]" title={row.field.sampleValue}>
                              = {row.field.sampleValue}
                            </div>
                          </td>
                          <td className="px-2.5 py-1.5">
                            <input
                              type="text"
                              value={row.tagName}
                              disabled={row.alreadyMapped}
                              onChange={(e) => {
                                const val = e.target.value;
                                setRows((prev) => prev.map((it, i) => (i === idx ? { ...it, tagName: val } : it)));
                              }}
                              className="w-full min-w-[140px] px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs font-mono focus:outline-none focus:border-sky-500 disabled:bg-slate-100 dark:disabled:bg-slate-900"
                            />
                          </td>
                          <td className="px-2.5 py-1.5">
                            <select
                              value={row.dataType}
                              disabled={row.alreadyMapped}
                              onChange={(e) => {
                                const val = e.target.value;
                                setRows((prev) => prev.map((it, i) => (i === idx ? { ...it, dataType: val } : it)));
                              }}
                              className="w-full px-1.5 py-1 border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs font-medium"
                            >
                              {TAG_DATA_TYPES.map((dt) => (
                                <option key={dt} value={dt}>{dt}</option>
                              ))}
                            </select>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </div>
        ) : null}
      </div>
    </Modal>
  );
}

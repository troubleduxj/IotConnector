import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Database, RefreshCw, Table2, Loader2, AlertTriangle, CheckCircle2, Sparkles } from 'lucide-react';
import {
  createTagsBatch,
  introspectChannelRDB,
  type GatewayChannel,
  type GatewayTag,
  type RDBIntrospectColumn,
  type RDBIntrospectTable,
} from '../../api';
import { Modal, Button, Badge } from '../../components/ui';
import { TAG_DATA_TYPES } from '../../utils/csv';
import { useI18n } from '../../i18n';

export interface RdbTableImporterModalProps {
  open: boolean;
  onClose: () => void;
  channel: GatewayChannel;
  draft: GatewayChannel;
  portText: string;
  existingTags: GatewayTag[];
  onImported: (importedCount: number, appliedTable?: string) => Promise<void>;
}

interface ColumnSelectionRow {
  col: RDBIntrospectColumn;
  selected: boolean;
  tagName: string;
  dataType: string;
  alreadyMapped: boolean;
}

function formatCellValue(v: unknown): string {
  if (v === null || v === undefined) return 'NULL';
  if (typeof v === 'object') {
    try {
      return JSON.stringify(v);
    } catch {
      return String(v);
    }
  }
  return String(v);
}

export default function RdbTableImporterModal({
  open,
  onClose,
  channel,
  draft,
  portText,
  existingTags,
  onImported,
}: RdbTableImporterModalProps): React.JSX.Element {
  const { t } = useI18n();
  const [tablesLoading, setTablesLoading] = useState(false);
  const [columnsLoading, setColumnsLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [engine, setEngine] = useState<string>('');
  const [tables, setTables] = useState<RDBIntrospectTable[]>([]);
  const [selectedTable, setSelectedTable] = useState<string>('');
  const [rows, setRows] = useState<ColumnSelectionRow[]>([]);
  const [preview, setPreview] = useState<Array<Record<string, unknown>>>([]);
  const [applyTableToChannel, setApplyTableToChannel] = useState(true);
  const [importing, setImporting] = useState(false);
  const [importSummary, setImportSummary] = useState<{ ok: number; fail: number; errors: string[] } | null>(null);

  const existingByName = useMemo(() => new Set(existingTags.map((tg) => tg.name.toLowerCase())), [existingTags]);
  const existingByAddr = useMemo(() => new Set(existingTags.map((tg) => tg.address.trim().toLowerCase())), [existingTags]);

  const requestBase = useMemo(() => {
    const parsedPort = Number(portText);
    return {
      host: draft.host,
      port: Number.isInteger(parsedPort) && parsedPort > 0 && parsedPort <= 65535 ? parsedPort : channel.port,
      params: draft.params,
    };
  }, [draft.host, draft.params, portText, channel.port]);

  const loadTableDetail = useCallback(
    async (tableName: string): Promise<void> => {
      if (!tableName) return;
      setSelectedTable(tableName);
      setColumnsLoading(true);
      setError(null);
      setImportSummary(null);
      try {
        const res = await introspectChannelRDB(channel.id, { ...requestBase, table: tableName });
        const cols = res.columns ?? [];
        const hasNonId = cols.some((c) => c.name.toLowerCase() !== 'id');
        setRows(
          cols.map((col) => {
            const defaultName = `${channel.name}.${col.name}`;
            const addr = col.suggestedAddress || `col:${col.name}`;
            const alreadyMapped =
              existingByName.has(defaultName.toLowerCase()) ||
              existingByAddr.has(addr.toLowerCase()) ||
              existingByAddr.has(col.name.toLowerCase());
            const defaultSelected = !alreadyMapped && (!hasNonId || col.name.toLowerCase() !== 'id');
            const dt = TAG_DATA_TYPES.includes(col.suggestedDataType as (typeof TAG_DATA_TYPES)[number])
              ? col.suggestedDataType
              : 'Float';
            return {
              col,
              selected: defaultSelected,
              tagName: defaultName,
              dataType: dt,
              alreadyMapped,
            };
          }),
        );
        setPreview(res.preview ?? []);
      } catch (e) {
        setError(e instanceof Error ? e.message : String(e));
        setRows([]);
        setPreview([]);
      } finally {
        setColumnsLoading(false);
      }
    },
    [channel.id, channel.name, existingByAddr, existingByName, requestBase],
  );

  const loadTables = useCallback(async (): Promise<void> => {
    setTablesLoading(true);
    setError(null);
    setImportSummary(null);
    try {
      const res = await introspectChannelRDB(channel.id, requestBase);
      const list = res.tables ?? [];
      setEngine(res.engine ?? '');
      setTables(list);
      const configuredTable = String(draft.params.table ?? '').trim();
      const autoPick =
        (configuredTable && list.find((tb) => tb.name.toLowerCase() === configuredTable.toLowerCase())?.name) ||
        (list.length === 1 ? list[0].name : '');
      if (autoPick) {
        await loadTableDetail(autoPick);
      } else {
        setSelectedTable('');
        setRows([]);
        setPreview([]);
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setTables([]);
      setSelectedTable('');
      setRows([]);
      setPreview([]);
    } finally {
      setTablesLoading(false);
    }
  }, [channel.id, draft.params.table, loadTableDetail, requestBase]);

  const wasOpenRef = useRef(false);

  useEffect(() => {
    if (open && !wasOpenRef.current) {
      setApplyTableToChannel(true);
      void loadTables();
    }
    wasOpenRef.current = open;
  }, [open, loadTables]);

  const selectedRows = useMemo(() => rows.filter((r) => r.selected && r.tagName.trim()), [rows]);

  const showApplyTableOption =
    Boolean(selectedTable) &&
    String(draft.params.queryMode ?? 'latest_row') !== 'custom_sql' &&
    String(draft.params.table ?? '').trim() !== selectedTable;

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
          address: item.col.suggestedAddress || `col:${item.col.name}`,
          dataType: item.dataType,
          unit: '',
          scale: 1,
          offset: 0,
          description: `${selectedTable}.${item.col.name}${item.col.sqlType ? ` (${item.col.sqlType})` : ''}`,
        })),
      });
      setImportSummary({ ok: res.createdCount, fail: 0, errors: [] });
      if (res.createdCount > 0) {
        await onImported(res.createdCount, showApplyTableOption && applyTableToChannel ? selectedTable : undefined);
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
          <Database className="w-4 h-4 text-teal-600 dark:text-teal-400" />
          {t('dev.rdb.importerTitle')} · {channel.name}
          {engine && <Badge tone="info">{engine.toUpperCase()}</Badge>}
        </span>
      }
      subtitle={t('dev.rdb.importerSubtitle')}
      maxWidthClass="max-w-5xl"
      footer={
        <div className="w-full flex flex-wrap items-center justify-between gap-3">
          <div>
            {showApplyTableOption && (
              <label className="inline-flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300 cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={applyTableToChannel}
                  onChange={(e) => setApplyTableToChannel(e.target.checked)}
                  className="rounded border-slate-300 dark:border-slate-600 text-teal-600 focus:ring-teal-500"
                />
                <span>{t('dev.rdb.applyTableToo', { table: selectedTable })}</span>
              </label>
            )}
          </div>
          <div className="flex items-center gap-2">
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
              {t('dev.rdb.importAction', { n: selectedRows.length })}
            </Button>
          </div>
        </div>
      }
    >
      <div className="space-y-4">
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
                ? t('dev.rdb.importDone', { n: importSummary.ok })
                : t('dev.rdb.importPartial', { ok: importSummary.ok, fail: importSummary.fail })}
            </div>
            {importSummary.errors.length > 0 && (
              <ul className="mt-1.5 list-disc list-inside space-y-0.5 font-mono text-[11px]">
                {importSummary.errors.slice(0, 5).map((err, i) => (
                  <li key={i}>{err}</li>
                ))}
              </ul>
            )}
          </div>
        )}

        <div className="grid grid-cols-1 md:grid-cols-12 gap-4 min-h-[360px]">
          {/* 左侧：数据表列表 */}
          <div className="md:col-span-4 lg:col-span-3 border border-slate-200 dark:border-slate-800 rounded-lg overflow-hidden flex flex-col bg-slate-50/60 dark:bg-slate-900/60">
            <div className="px-3 py-2 border-b border-slate-200 dark:border-slate-800 flex items-center justify-between gap-2 bg-slate-50 dark:bg-slate-800/70">
              <span className="text-xs font-bold text-slate-700 dark:text-slate-200">
                {t('dev.rdb.tablesTitle', { n: tables.length })}
              </span>
              <button
                type="button"
                onClick={() => void loadTables()}
                disabled={tablesLoading}
                title={t('dev.rdb.refreshTables')}
                aria-label={t('dev.rdb.refreshTables')}
                className="p-1 text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 rounded hover:bg-slate-100 dark:hover:bg-slate-700 disabled:opacity-40"
              >
                <RefreshCw className={`w-3.5 h-3.5 ${tablesLoading ? 'animate-spin' : ''}`} />
              </button>
            </div>
            <div className="flex-1 overflow-y-auto max-h-[420px] divide-y divide-slate-100 dark:divide-slate-800">
              {tablesLoading ? (
                <div className="p-6 text-center text-xs text-slate-500 dark:text-slate-400 flex flex-col items-center gap-2">
                  <Loader2 className="w-4 h-4 animate-spin text-teal-600" />
                  <span>{t('dev.rdb.loadingTables')}</span>
                </div>
              ) : tables.length === 0 ? (
                <div className="p-6 text-center text-xs text-slate-500 dark:text-slate-400">{t('dev.rdb.noTables')}</div>
              ) : (
                tables.map((tb) => {
                  const active = tb.name === selectedTable;
                  return (
                    <button
                      key={tb.name}
                      type="button"
                      onClick={() => void loadTableDetail(tb.name)}
                      className={`w-full px-3 py-2 text-left text-xs flex items-center justify-between gap-2 transition-colors ${
                        active
                          ? 'bg-teal-50 dark:bg-teal-500/15 text-teal-800 dark:text-teal-200 font-bold'
                          : 'text-slate-700 dark:text-slate-300 hover:bg-slate-100/80 dark:hover:bg-slate-800/60'
                      }`}
                    >
                      <span className="inline-flex items-center gap-1.5 min-w-0">
                        <Table2 className="w-3.5 h-3.5 shrink-0 opacity-75" />
                        <span className="font-mono truncate" title={tb.name}>{tb.name}</span>
                      </span>
                      <span className="text-[10px] px-1.5 py-0.5 rounded bg-slate-200/70 dark:bg-slate-800 text-slate-600 dark:text-slate-400 uppercase shrink-0">
                        {tb.type || 'table'}
                      </span>
                    </button>
                  );
                })
              )}
            </div>
          </div>

          {/* 右侧：列映射 + 样本预览 */}
          <div className="md:col-span-8 lg:col-span-9 flex flex-col gap-4 min-w-0">
            {!selectedTable ? (
              <div className="flex-1 border border-dashed border-slate-300 dark:border-slate-700 rounded-lg p-8 flex items-center justify-center text-xs text-slate-500 dark:text-slate-400 text-center">
                {t('dev.rdb.selectTableHint')}
              </div>
            ) : columnsLoading ? (
              <div className="flex-1 border border-slate-200 dark:border-slate-800 rounded-lg p-8 flex flex-col items-center justify-center gap-2 text-xs text-slate-500 dark:text-slate-400">
                <Loader2 className="w-5 h-5 animate-spin text-teal-600" />
                <span>{t('dev.rdb.loadingColumns')}</span>
              </div>
            ) : (
              <>
                {/* 列勾选清单 */}
                <div className="border border-slate-200 dark:border-slate-800 rounded-lg overflow-hidden">
                  <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/70 border-b border-slate-200 dark:border-slate-800 flex items-center justify-between gap-2">
                    <span className="text-xs font-bold text-slate-700 dark:text-slate-200">
                      {t('dev.rdb.columnsTitle', { selected: selectedRows.length, total: rows.length })}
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
                  <div className="overflow-x-auto max-h-[240px] overflow-y-auto">
                    <table className="w-full text-left text-xs">
                      <thead className="sticky top-0 bg-slate-50 dark:bg-slate-800 text-slate-500 dark:text-slate-400 text-[11px] font-bold border-b border-slate-200 dark:border-slate-700">
                        <tr>
                          <th className="px-3 py-2 w-8" />
                          <th className="px-3 py-2">{t('dev.rdb.colName')}</th>
                          <th className="px-3 py-2">{t('dev.rdb.tagName')}</th>
                          <th className="px-3 py-2 w-28">{t('dev.rdb.dataType')}</th>
                          <th className="px-3 py-2">{t('dev.rdb.address')}</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                        {rows.map((row, idx) => (
                          <tr
                            key={row.col.name}
                            className={row.alreadyMapped ? 'opacity-60 bg-slate-50/50 dark:bg-slate-900/40' : 'hover:bg-slate-50/80 dark:hover:bg-slate-800/40'}
                          >
                            <td className="px-3 py-2">
                              <input
                                type="checkbox"
                                checked={row.selected}
                                disabled={row.alreadyMapped}
                                aria-label={row.col.name}
                                onChange={(e) => {
                                  const checked = e.target.checked;
                                  setRows((prev) => prev.map((it, i) => (i === idx ? { ...it, selected: checked } : it)));
                                }}
                                className="rounded border-slate-300 dark:border-slate-600 text-teal-600 focus:ring-teal-500"
                              />
                            </td>
                            <td className="px-3 py-2 font-mono">
                              <div className="flex items-center gap-1.5 flex-wrap">
                                <span className="font-bold text-slate-800 dark:text-slate-100">{row.col.name}</span>
                                {row.col.sqlType && (
                                  <span className="text-[10px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-slate-500 dark:text-slate-400">
                                    {row.col.sqlType}
                                  </span>
                                )}
                                {row.alreadyMapped && (
                                  <Badge tone="good">{t('dev.rdb.alreadyMapped')}</Badge>
                                )}
                              </div>
                            </td>
                            <td className="px-3 py-1.5">
                              <input
                                type="text"
                                value={row.tagName}
                                disabled={row.alreadyMapped}
                                onChange={(e) => {
                                  const val = e.target.value;
                                  setRows((prev) => prev.map((it, i) => (i === idx ? { ...it, tagName: val } : it)));
                                }}
                                className="w-full min-w-[150px] px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs font-mono focus:outline-none focus:border-teal-500 disabled:bg-slate-100 dark:disabled:bg-slate-900"
                              />
                            </td>
                            <td className="px-3 py-1.5">
                              <select
                                value={row.dataType}
                                disabled={row.alreadyMapped}
                                onChange={(e) => {
                                  const val = e.target.value;
                                  setRows((prev) => prev.map((it, i) => (i === idx ? { ...it, dataType: val } : it)));
                                }}
                                className="w-full px-2 py-1 border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs font-medium"
                              >
                                {TAG_DATA_TYPES.map((dt) => (
                                  <option key={dt} value={dt}>{dt}</option>
                                ))}
                              </select>
                            </td>
                            <td className="px-3 py-2 font-mono text-teal-700 dark:text-teal-300 whitespace-nowrap">
                              {row.col.suggestedAddress || `col:${row.col.name}`}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>

                {/* 前 5 行样本数据预览 */}
                <div className="border border-slate-200 dark:border-slate-800 rounded-lg overflow-hidden">
                  <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/70 border-b border-slate-200 dark:border-slate-800 text-xs font-bold text-slate-700 dark:text-slate-200">
                    {t('dev.rdb.previewTitle', { n: preview.length })}
                  </div>
                  {preview.length === 0 ? (
                    <div className="p-4 text-center text-xs text-slate-500 dark:text-slate-400">
                      {t('dev.rdb.noPreviewRows')}
                    </div>
                  ) : (
                    <div className="overflow-x-auto max-h-[160px] overflow-y-auto">
                      <table className="w-full text-left text-[11px] font-mono tabular-nums">
                        <thead className="bg-slate-50/70 dark:bg-slate-800/40 text-slate-500 dark:text-slate-400 border-b border-slate-200 dark:border-slate-800">
                          <tr>
                            {rows.map((r) => (
                              <th key={r.col.name} className="px-2.5 py-1.5 whitespace-nowrap font-semibold">
                                {r.col.name}
                              </th>
                            ))}
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                          {preview.map((rec, rIdx) => (
                            <tr key={rIdx} className="hover:bg-slate-50/60 dark:hover:bg-slate-800/30">
                              {rows.map((r) => {
                                const raw = rec[r.col.name];
                                const isNull = raw === null || raw === undefined;
                                return (
                                  <td
                                    key={r.col.name}
                                    className={`px-2.5 py-1.5 whitespace-nowrap max-w-[180px] truncate ${
                                      isNull ? 'text-slate-400 italic' : 'text-slate-700 dark:text-slate-200'
                                    }`}
                                    title={formatCellValue(raw)}
                                  >
                                    {formatCellValue(raw)}
                                  </td>
                                );
                              })}
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </>
            )}
          </div>
        </div>
      </div>
    </Modal>
  );
}

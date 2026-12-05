import React, { useEffect, useMemo, useState } from 'react';
import { ShieldCheck, Play, Loader2, Download, AlertTriangle, Terminal, Sparkles } from 'lucide-react';
import {
  executeDatabaseQuery,
  type DatabaseDriverDescriptor, type DatabaseQueryResult, type DatabaseSink,
} from '../../api';
import { downloadBlobCsv, escapeCsvCell } from '../../utils/csv';
import { toast } from '../../components/Toast';
import { useI18n } from '../../i18n';
import { useAuth, ROLE_MIN_HINT } from '../../auth';

interface Props {
  sink: DatabaseSink;
  driver?: DatabaseDriverDescriptor;
}

/** 将驱动默认模板中的占位库名/Bucket/超级表替换为当前数据源的实际配置值 */
function personalizeTemplate(raw: string, sink: DatabaseSink): string {
  const params = sink.params ?? {};
  let out = raw;
  const db = typeof params.database === 'string' && params.database.trim() ? params.database.trim().replace(/^root\./, '') : '';
  const bucket = typeof params.bucket === 'string' && params.bucket.trim() ? params.bucket.trim() : '';
  const st = typeof params.superTable === 'string' && params.superTable.trim() ? params.superTable.trim() : '';
  const meas = typeof params.measurement === 'string' && params.measurement.trim() ? params.measurement.trim() : '';
  if (db) out = out.replaceAll('factory_bridge', db);
  if (bucket) out = out.replaceAll('factory_bridge', bucket);
  if (st) out = out.replaceAll('st_factory_equipment', st);
  if (meas) out = out.replaceAll('fb_points', meas);
  return out;
}

function formatCell(value: unknown): string {
  if (value === null || value === undefined) return 'NULL';
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}

export default function SinkQueryTab({ sink, driver }: Props): React.JSX.Element {
  const { t, lang } = useI18n();
  const { can } = useAuth();
  const canEngineer = can('engineer');

  const templates = useMemo(
    () =>
      (driver?.queryTemplates ?? []).map((tpl) => ({
        label: lang === 'zh' ? tpl.label : tpl.labelEn,
        query: personalizeTemplate(tpl.query, sink),
      })),
    [driver, sink, lang],
  );

  const [queryText, setQueryText] = useState(templates[0]?.query ?? '');
  const [maxRows, setMaxRows] = useState(100);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<DatabaseQueryResult | null>(null);

  useEffect(() => {
    setQueryText(templates[0]?.query ?? '');
    setResult(null);
    setError(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sink.id]);

  const runQuery = async (): Promise<void> => {
    if (!queryText.trim()) {
      toast(lang === 'zh' ? '请先输入查询语句' : 'Please enter a query', false);
      return;
    }
    setRunning(true);
    setError(null);
    try {
      const res = await executeDatabaseQuery(sink.id, queryText, maxRows);
      setResult(res);
    } catch (e) {
      const msg = String((e as Error).message ?? e);
      setError(msg);
      setResult(null);
    } finally {
      setRunning(false);
    }
  };

  const exportCsv = (): void => {
    if (!result || result.columns.length === 0) return;
    const header = result.columns.map((c) => escapeCsvCell(c)).join(',');
    const body = result.rows
      .map((row) => row.map((cell) => escapeCsvCell(cell === null || cell === undefined ? '' : formatCell(cell))).join(','))
      .join('\n');
    downloadBlobCsv(`${sink.id}_query_${Date.now()}.csv`, `${header}\n${body}`);
    toast(lang === 'zh' ? '查询结果已导出 CSV' : 'Exported CSV');
  };

  const disabledReason = !canEngineer
    ? ROLE_MIN_HINT.engineer
    : !sink.enabled
    ? (lang === 'zh' ? '数据源已停用，请先启用后再探查' : 'Enable this data source before querying')
    : undefined;

  return (
    <div className="space-y-4">
      {/* 只读安全沙箱提示条 */}
      <div className="flex items-start gap-2.5 p-3.5 rounded-lg bg-emerald-50/70 dark:bg-emerald-950/35 border border-emerald-200 dark:border-emerald-800 text-xs">
        <ShieldCheck className="w-4 h-4 text-emerald-600 dark:text-emerald-400 shrink-0 mt-0.5" />
        <div className="space-y-0.5">
          <div className="flex items-center gap-2 flex-wrap">
            <span className="font-bold text-emerald-800 dark:text-emerald-200">{t('db.query.badge')}</span>
            {driver?.queryLanguage && (
              <span className="px-1.5 py-0.5 rounded font-mono text-[10px] font-semibold bg-white/80 dark:bg-slate-900 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
                {driver.queryLanguage}
              </span>
            )}
          </div>
          <p className="text-emerald-700/90 dark:text-emerald-300/80">{t('db.query.guardHint')}</p>
        </div>
      </div>

      {/* 快捷查询模板芯片 */}
      {templates.length > 0 && (
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1 text-xs font-semibold text-slate-500 dark:text-slate-400">
            <Sparkles className="w-3.5 h-3.5 text-indigo-500" />
            {t('db.query.templates')}
          </span>
          {templates.map((tpl) => (
            <button
              key={tpl.label}
              type="button"
              onClick={() => {
                setQueryText(tpl.query);
                setError(null);
              }}
              className="px-2.5 py-1 rounded-md text-xs font-medium border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:border-indigo-400 hover:text-indigo-600 dark:hover:text-indigo-300 transition-colors"
            >
              {tpl.label}
            </button>
          ))}
        </div>
      )}

      {/* 深色技术查询面板（规范 §5.7） */}
      <div className="bg-slate-900 rounded-xl border border-slate-700 shadow-inner overflow-hidden">
        <div className="bg-slate-800 border-b border-slate-700 px-4 py-2 flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className="w-2.5 h-2.5 rounded-full bg-rose-500/80" />
            <span className="w-2.5 h-2.5 rounded-full bg-amber-500/80" />
            <span className="w-2.5 h-2.5 rounded-full bg-emerald-500/80" />
            <span className="ml-2 text-xs font-mono text-slate-400 flex items-center gap-1.5">
              <Terminal className="w-3.5 h-3.5" />
              {driver?.queryLanguage || sink.driver} · {sink.status.database || sink.id}
            </span>
          </div>
          <span className="text-[11px] font-mono text-slate-400">Ctrl + Enter</span>
        </div>
        <textarea
          rows={5}
          spellCheck={false}
          disabled={!canEngineer}
          value={queryText}
          placeholder={t('db.query.placeholder')}
          onChange={(e) => setQueryText(e.target.value)}
          onKeyDown={(e) => {
            if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && !running && canEngineer && sink.enabled) {
              e.preventDefault();
              void runQuery();
            }
          }}
          className="w-full p-4 bg-slate-900 text-slate-100 font-mono text-sm leading-relaxed focus:outline-none resize-y placeholder:text-slate-500 disabled:opacity-60"
        />
        <div className="bg-slate-800/80 border-t border-slate-700 px-4 py-2.5 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-xs text-slate-300">
            <label htmlFor="db-query-max-rows" className="text-slate-400">{t('db.query.maxRows')}:</label>
            <select
              id="db-query-max-rows"
              value={maxRows}
              onChange={(e) => setMaxRows(Number(e.target.value))}
              className="bg-slate-900 border border-slate-700 text-slate-200 rounded px-2 py-1 text-xs font-mono"
            >
              <option value={50}>50</option>
              <option value={100}>100</option>
              <option value={200}>200</option>
            </select>
          </div>
          <button
            type="button"
            disabled={running || !canEngineer || !sink.enabled}
            title={disabledReason}
            onClick={() => void runQuery()}
            className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-md text-xs font-bold bg-indigo-600 text-white hover:bg-indigo-500 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
          >
            {running ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Play className="w-3.5 h-3.5" />}
            {running ? t('db.query.running') : t('db.query.run')}
          </button>
        </div>
      </div>

      {/* 安全拦截或查询报错 */}
      {error && (
        <div className="flex items-start gap-2.5 p-3.5 rounded-lg bg-rose-50 dark:bg-rose-950/40 border border-rose-200 dark:border-rose-800 text-xs text-rose-700 dark:text-rose-300">
          <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
          <div className="font-mono break-all">{error}</div>
        </div>
      )}

      {/* 结构化结果表与 CSV 导出 */}
      {result && (
        <div className="space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
            <div className="flex items-center gap-2">
              <span className="font-mono font-semibold text-slate-700 dark:text-slate-200">
                {t('db.query.resultMeta', { rows: result.rowCount, ms: result.durationMs })}
              </span>
              {result.truncated && (
                <span className="px-2 py-0.5 rounded-full text-[10px] font-bold bg-amber-100 dark:bg-amber-950 text-amber-700 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                  {t('db.query.truncated')}
                </span>
              )}
            </div>
            {result.rows.length > 0 && (
              <button
                type="button"
                onClick={exportCsv}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md text-xs font-semibold border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700"
              >
                <Download className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400" />
                {t('db.query.exportCsv')}
              </button>
            )}
          </div>

          <div className="border border-slate-200 dark:border-slate-800 rounded-lg overflow-auto max-h-[420px] fb-scroll-subtle">
            {result.rows.length === 0 ? (
              <div className="p-8 text-center text-xs text-slate-400">{t('db.query.emptyResult')}</div>
            ) : (
              <table className="w-full text-left text-xs border-collapse">
                <thead className="sticky top-0 bg-slate-50 dark:bg-slate-800 border-b border-slate-200 dark:border-slate-700 text-[11px] font-bold text-slate-500 dark:text-slate-300">
                  <tr>
                    <th className="px-3 py-2 w-10 text-right text-slate-400">#</th>
                    {result.columns.map((col) => (
                      <th key={col} className="px-3 py-2 font-mono whitespace-nowrap">{col}</th>
                    ))}
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800 font-mono">
                  {result.rows.map((row, rIdx) => (
                    <tr key={rIdx} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-3 py-1.5 text-right text-slate-400 select-none">{rIdx + 1}</td>
                      {row.map((cell, cIdx) => {
                        const text = formatCell(cell);
                        const isNull = cell === null || cell === undefined;
                        return (
                          <td
                            key={cIdx}
                            title={text.length > 48 ? text : undefined}
                            className={`px-3 py-1.5 max-w-[260px] truncate ${
                              isNull ? 'text-slate-400 italic' : 'text-slate-800 dark:text-slate-100'
                            }`}
                          >
                            {text}
                          </td>
                        );
                      })}
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

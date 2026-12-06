import React, { useRef, useState } from 'react';
import { Upload, CheckCircle2, AlertTriangle, FileSpreadsheet, Loader2 } from 'lucide-react';
import type { Protocol } from '../../shared';
import { createTagsBatch, type GatewayChannel } from '../../api';
import { Modal, Button, Badge } from '../../components/ui';
import { parseAndValidateTagCsv, type CsvTagPreviewRow } from '../../utils/csv';
import { useI18n } from '../../i18n';

export interface CsvImportWizardProps {
  open: boolean;
  onClose: () => void;
  channel: GatewayChannel;
  existingTagNames: Set<string>;
  onImported: (importedCount: number) => Promise<void>;
}

interface FailedImportRow {
  lineNumber: number;
  name: string;
  reason: string;
}

export default function CsvImportWizard({
  open,
  onClose,
  channel,
  existingTagNames,
  onImported,
}: CsvImportWizardProps): React.JSX.Element {
  const { t } = useI18n();
  const fileRef = useRef<HTMLInputElement | null>(null);
  const [fileName, setFileName] = useState('');
  const [rows, setRows] = useState<CsvTagPreviewRow[]>([]);
  const [importing, setImporting] = useState(false);
  const [progress, setProgress] = useState({ done: 0, total: 0 });
  const [result, setResult] = useState<{ okCount: number; failed: FailedImportRow[] } | null>(null);

  const validRows = rows.filter((r) => r.valid);
  const invalidRows = rows.filter((r) => !r.valid);

  const reset = (): void => {
    setFileName('');
    setRows([]);
    setImporting(false);
    setProgress({ done: 0, total: 0 });
    setResult(null);
  };

  const handleClose = (): void => {
    if (importing) return;
    reset();
    onClose();
  };

  const handleFile = async (file: File): Promise<void> => {
    setFileName(file.name);
    setResult(null);
    const content = await file.text();
    const parsed = parseAndValidateTagCsv(
      content,
      channel.protocol as Protocol,
      channel.id,
      existingTagNames,
      t('dev.csvImportDesc'),
    );
    setRows(parsed.rows);
  };

  const executeImport = async (): Promise<void> => {
    if (validRows.length === 0 || importing) return;
    setImporting(true);
    setProgress({ done: 0, total: validRows.length });
    const failed: FailedImportRow[] = [];
    let okCount = 0;

    // 分片调用原子批量建位号接口（单批最多 500 条），避免逐条写盘与重复热重载
    const chunkSize = 500;
    for (let i = 0; i < validRows.length; i += chunkSize) {
      const chunk = validRows.slice(i, i + chunkSize);
      try {
        const res = await createTagsBatch({
          channelId: channel.id,
          skipDuplicates: true,
          tags: chunk.map((r) => r.payload),
        });
        okCount += res.createdCount;
      } catch (e) {
        const reason = e instanceof Error ? e.message : String(e);
        for (const row of chunk) {
          failed.push({ lineNumber: row.lineNumber, name: row.name, reason });
        }
      }
      setProgress({ done: Math.min(i + chunk.length, validRows.length), total: validRows.length });
    }

    setResult({ okCount, failed });
    setImporting(false);
    if (okCount > 0) {
      await onImported(okCount);
    }
  };

  return (
    <Modal
      open={open}
      onClose={handleClose}
      title={`${t('dev.tags.importCsv')} · ${channel.name}`}
      subtitle={t('csv.subtitle', { protocol: channel.protocol })}
      maxWidthClass="max-w-3xl"
      footer={
        <>
          <Button variant="secondary" size="sm" onClick={handleClose} disabled={importing}>
            {result ? t('diag.close') : t('common.cancel')}
          </Button>
          {!result && (
            <Button
              variant="primary"
              size="sm"
              loading={importing}
              disabled={validRows.length === 0 || importing}
              onClick={() => void executeImport()}
            >
              {t('csv.importBtn', { n: validRows.length })}
            </Button>
          )}
        </>
      }
    >
      <div className="space-y-4">
        <input
          ref={fileRef}
          type="file"
          accept=".csv,text/csv"
          className="hidden"
          onChange={(e) => {
            const f = e.target.files?.[0];
            if (f) void handleFile(f);
            e.target.value = '';
          }}
        />

        {/* 选择文件区 */}
        <div className="flex flex-wrap items-center justify-between gap-3 p-4 rounded-lg border border-dashed border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/40">
          <div className="flex items-center gap-3 min-w-0">
            <FileSpreadsheet className="w-5 h-5 text-indigo-600 dark:text-indigo-400 shrink-0" />
            <div className="min-w-0">
              <div className="text-xs font-bold text-slate-800 dark:text-slate-100 truncate">
                {fileName || t('csv.pickPrompt')}
              </div>
              <div className="text-[11px] text-slate-500 dark:text-slate-400">
                {t('csv.pickHint', { protocol: channel.protocol })}
              </div>
            </div>
          </div>
          <Button
            variant="secondary"
            size="sm"
            disabled={importing}
            icon={<Upload className="w-3.5 h-3.5" />}
            onClick={() => fileRef.current?.click()}
          >
            {fileName ? t('csv.repickBtn') : t('csv.pickBtn')}
          </Button>
        </div>

        {/* 校验统计汇总 */}
        {rows.length > 0 && (
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <Badge tone="neutral">{t('csv.statTotal', { n: rows.length })}</Badge>
            <Badge tone="good" dot>{t('csv.statValid', { n: validRows.length })}</Badge>
            {invalidRows.length > 0 && <Badge tone="bad" dot>{t('csv.statInvalid', { n: invalidRows.length })}</Badge>}
          </div>
        )}

        {/* 导入进度条 */}
        {importing && (
          <div className="space-y-1.5">
            <div className="flex items-center justify-between text-xs font-mono text-slate-600 dark:text-slate-300">
              <span className="inline-flex items-center gap-1.5">
                <Loader2 className="w-3.5 h-3.5 animate-spin text-indigo-600" />
                {t('csv.writing')}
              </span>
              <span className="tabular-nums">{progress.done} / {progress.total}</span>
            </div>
            <div className="w-full h-2 bg-slate-200 dark:bg-slate-800 rounded-full overflow-hidden">
              <div
                className="h-full bg-indigo-600 transition-all duration-200"
                style={{ width: `${progress.total > 0 ? Math.round((progress.done / progress.total) * 100) : 0}%` }}
              />
            </div>
          </div>
        )}

        {/* 导入结果报告 */}
        {result && (
          <div
            className={`p-3.5 rounded-lg border text-xs space-y-2 ${
              result.failed.length === 0
                ? 'bg-emerald-50 border-emerald-200 text-emerald-800 dark:bg-emerald-500/15 dark:border-emerald-500/35 dark:text-emerald-300'
                : 'bg-amber-50 border-amber-200 text-amber-800 dark:bg-amber-500/15 dark:border-amber-500/35 dark:text-amber-300'
            }`}
          >
            <div className="font-bold flex items-center gap-1.5">
              {result.failed.length === 0 ? <CheckCircle2 className="w-4 h-4" /> : <AlertTriangle className="w-4 h-4" />}
              {t('csv.doneSummary', { ok: result.okCount, fail: result.failed.length, skip: invalidRows.length })}
            </div>
            {result.failed.length > 0 && (
              <ul className="list-disc pl-5 space-y-0.5 font-mono text-[11px]">
                {result.failed.map((f) => (
                  <li key={f.lineNumber}>
                    {t('csv.failRow', { line: f.lineNumber, name: f.name, reason: f.reason })}
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}

        {/* 预校验预览表 */}
        {rows.length > 0 && (
          <div className="border border-slate-200 dark:border-slate-800 rounded-lg overflow-hidden">
            <div className="max-h-64 overflow-auto">
              <table className="w-full text-left text-xs">
                <thead className="sticky top-0 bg-slate-50 dark:bg-slate-800 border-b border-slate-200 dark:border-slate-700 text-[11px] font-bold text-slate-500 dark:text-slate-400">
                  <tr>
                    <th className="px-3 py-2">{t('csv.colLine')}</th>
                    <th className="px-3 py-2">{t('dev.col.name')}</th>
                    <th className="px-3 py-2">{t('dev.col.address')}</th>
                    <th className="px-3 py-2">{t('dev.col.type')}</th>
                    <th className="px-3 py-2">{t('csv.colResult')}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                  {rows.slice(0, 200).map((row) => (
                    <tr
                      key={row.lineNumber}
                      className={row.valid ? '' : 'bg-rose-50/50 dark:bg-rose-500/10'}
                    >
                      <td className="px-3 py-2 font-mono tabular-nums text-slate-500 dark:text-slate-400">#{row.lineNumber}</td>
                      <td className="px-3 py-2 font-mono font-semibold text-slate-800 dark:text-slate-100">{row.name || '—'}</td>
                      <td className="px-3 py-2 font-mono text-slate-600 dark:text-slate-300">{row.address || '—'}</td>
                      <td className="px-3 py-2 font-mono text-slate-600 dark:text-slate-300">{row.dataType}</td>
                      <td className="px-3 py-2">
                        {row.valid ? (
                          <span className="text-emerald-600 dark:text-emerald-400 font-semibold">{t('csv.pass')}</span>
                        ) : (
                          <span className="text-rose-600 dark:text-rose-400 font-semibold">✗ {row.errors.join('；')}</span>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {rows.length > 200 && (
              <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/60 text-[11px] text-slate-500 dark:text-slate-400 border-t border-slate-200 dark:border-slate-800">
                {t('csv.previewCap', { n: validRows.length })}
              </div>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}

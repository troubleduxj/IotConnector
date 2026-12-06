import React, { useMemo, useRef, useState } from 'react';
import {
  BookMarked,
  Search,
  Plus,
  Copy,
  Edit2,
  Trash2,
  Download,
  Upload,
  ChevronDown,
  ChevronUp,
  Rocket,
} from 'lucide-react';
import { PROTOCOL_CONFIGS, type Protocol } from '../../shared';
import { createTemplate, deleteTemplate, type DeviceTemplate } from '../../api';
import { Badge, Button } from '../../components/ui';
import { useI18n } from '../../i18n';
import { ROLE_MIN_HINT } from '../../auth';
import { toast } from '../../components/Toast';
import { confirmDialog } from '../../components/confirm';

export interface DeviceTemplateLibraryProps {
  templates: DeviceTemplate[];
  canEngineer: boolean;
  onRefresh: () => Promise<void>;
  onCreateChannelFromTemplate: (tpl: DeviceTemplate) => void;
  onOpenEditor: (mode: 'create' | 'edit', initial?: DeviceTemplate | null) => void;
}

export default function DeviceTemplateLibrary({
  templates,
  canEngineer,
  onRefresh,
  onCreateChannelFromTemplate,
  onOpenEditor,
}: DeviceTemplateLibraryProps): React.JSX.Element {
  const { t } = useI18n();
  const [search, setSearch] = useState('');
  const [protoFilter, setProtoFilter] = useState('All');
  const [sourceFilter, setSourceFilter] = useState<'all' | 'builtin' | 'custom'>('all');
  const [expandedId, setExpandedId] = useState<string | null>(null);
  const importInputRef = useRef<HTMLInputElement | null>(null);

  const protocols = useMemo(
    () => ['All', ...Array.from(new Set(templates.map((item) => item.protocol)))],
    [templates],
  );

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return templates.filter((item) => {
      if (protoFilter !== 'All' && item.protocol !== protoFilter) return false;
      if (sourceFilter === 'builtin' && !item.builtIn) return false;
      if (sourceFilter === 'custom' && item.builtIn) return false;
      if (!q) return true;
      return [item.name, item.vendor ?? '', item.model ?? '', item.category ?? '', item.protocol, item.description ?? '']
        .some((v) => v.toLowerCase().includes(q));
    });
  }, [templates, search, protoFilter, sourceFilter]);

  const exportTemplateJson = (tpl: DeviceTemplate): void => {
    const bundle = {
      format: 'factorybridge-template@1',
      exportedAt: new Date().toISOString(),
      template: {
        name: tpl.name,
        vendor: tpl.vendor,
        model: tpl.model,
        category: tpl.category,
        protocol: tpl.protocol,
        defaultPort: tpl.defaultPort,
        pollIntervalMs: tpl.pollIntervalMs,
        defaultParams: tpl.defaultParams ?? {},
        description: tpl.description,
        tags: tpl.tags,
      },
    };
    const blob = new Blob([JSON.stringify(bundle, null, 2)], { type: 'application/json' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = `${tpl.name.replace(/[^A-Za-z0-9_\u4e00-\u9fa5-]+/g, '_')}.template.json`;
    a.click();
    URL.revokeObjectURL(a.href);
  };

  const handleImportJson = async (file: File): Promise<void> => {
    try {
      const parsed = JSON.parse(await file.text());
      const created = await createTemplate(parsed);
      await onRefresh();
      toast(t('dev.tpl.imported', { name: created.name, n: created.tags.length }));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    }
  };

  const handleDelete = async (tpl: DeviceTemplate): Promise<void> => {
    if (tpl.builtIn || !canEngineer) return;
    const ok = await confirmDialog({
      title: t('dev.tpl.deleteConfirmTitle', { name: tpl.name }),
      message: t('dev.tpl.deleteConfirmMsg'),
      danger: true,
    });
    if (!ok) return;
    try {
      await deleteTemplate(tpl.id);
      await onRefresh();
      toast(t('dev.tpl.deleted', { name: tpl.name }));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    }
  };

  return (
    <div className="space-y-4">
      <input
        ref={importInputRef}
        type="file"
        accept=".json,application/json"
        className="hidden"
        onChange={(e) => {
          const f = e.target.files?.[0];
          if (f) void handleImportJson(f);
          e.target.value = '';
        }}
      />

      <div className="flex flex-wrap items-center justify-between gap-3 bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-xl p-4">
        <div className="flex flex-wrap items-center gap-2 flex-1 min-w-[240px]">
          <div className="relative w-full sm:w-72">
            <Search className="w-3.5 h-3.5 text-slate-400 absolute left-3 top-2.5" />
            <input
              aria-label={t('dev.tpl.searchPlaceholder')}
              placeholder={t('dev.tpl.searchPlaceholder')}
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="w-full pl-8 pr-3 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-lg text-xs focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
            />
          </div>
          <select
            aria-label={t('dev.field.protocol')}
            value={protoFilter}
            onChange={(e) => setProtoFilter(e.target.value)}
            className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 rounded-lg text-xs"
          >
            {protocols.map((p) => (
              <option key={p} value={p}>{p === 'All' ? t('dev.tpl.allProtocols') : p}</option>
            ))}
          </select>
          <select
            aria-label={t('dev.tpl.allTypes')}
            value={sourceFilter}
            onChange={(e) => setSourceFilter(e.target.value as 'all' | 'builtin' | 'custom')}
            className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 rounded-lg text-xs"
          >
            <option value="all">{t('dev.tpl.allTypes')}</option>
            <option value="builtin">{t('dev.tpl.builtInBadge')}</option>
            <option value="custom">{t('dev.tpl.customBadge')}</option>
          </select>
        </div>

        <div className="flex items-center gap-2 flex-wrap shrink-0">
          <Button
            variant="secondary"
            size="sm"
            disabled={!canEngineer}
            title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
            icon={<Upload className="w-3.5 h-3.5" />}
            onClick={() => importInputRef.current?.click()}
          >
            {t('dev.tpl.importJson')}
          </Button>
          <Button
            variant="primary"
            size="sm"
            disabled={!canEngineer}
            title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
            icon={<Plus className="w-3.5 h-3.5" />}
            onClick={() => onOpenEditor('create', null)}
          >
            {t('dev.tpl.createCustom')}
          </Button>
        </div>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        {filtered.map((tpl) => {
          const meta = PROTOCOL_CONFIGS[tpl.protocol as Protocol];
          const isExpanded = expandedId === tpl.id;
          return (
            <div
              key={tpl.id}
              className="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-xl p-4 flex flex-col justify-between gap-3 shadow-sm hover:border-indigo-300 dark:hover:border-indigo-500/40 transition-colors"
            >
              <div className="space-y-2">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <BookMarked className="w-4 h-4 text-violet-600 dark:text-violet-400 shrink-0" />
                      <h3 className="font-bold text-sm text-slate-900 dark:text-slate-100 truncate">{tpl.name}</h3>
                      <Badge tone={tpl.builtIn ? 'info' : 'brand'}>
                        {tpl.builtIn ? t('dev.tpl.builtInBadge') : t('dev.tpl.customBadge')}
                      </Badge>
                    </div>
                    <div className="flex items-center gap-2 flex-wrap mt-1.5 text-[11px] text-slate-500 dark:text-slate-400">
                      <span className={`px-1.5 py-0.5 rounded font-bold border ${meta?.color ?? 'border-slate-300 text-slate-600'}`}>
                        {tpl.protocol}
                      </span>
                      {tpl.category && <span>{tpl.category}</span>}
                      {tpl.vendor && <span>· {tpl.vendor}</span>}
                      {tpl.model && <span className="font-mono">({tpl.model})</span>}
                      <span className="font-mono text-indigo-600 dark:text-indigo-400 font-semibold">
                        · {t('dev.tpl.tagCount', { n: tpl.tags.length })}
                      </span>
                    </div>
                  </div>
                </div>

                {tpl.description && (
                  <p className="text-xs text-slate-600 dark:text-slate-400 leading-relaxed">{tpl.description}</p>
                )}

                <button
                  type="button"
                  onClick={() => setExpandedId(isExpanded ? null : tpl.id)}
                  className="inline-flex items-center gap-1 text-[11px] font-semibold text-indigo-600 dark:text-indigo-400 hover:underline"
                >
                  {isExpanded ? <ChevronUp className="w-3.5 h-3.5" /> : <ChevronDown className="w-3.5 h-3.5" />}
                  {isExpanded ? t('dev.tpl.collapsePreview') : t('dev.tpl.expandPreview', { n: tpl.tags.length })}
                </button>

                {isExpanded && (
                  <div className="border border-slate-200 dark:border-slate-800 rounded-lg overflow-hidden max-h-48 overflow-y-auto">
                    <table className="w-full text-left text-[11px] font-mono">
                      <thead className="bg-slate-50 dark:bg-slate-800/70 text-slate-500 dark:text-slate-400 border-b border-slate-200 dark:border-slate-800">
                        <tr>
                          <th className="px-2.5 py-1">Key</th>
                          <th className="px-2.5 py-1">{t('dev.col.address')}</th>
                          <th className="px-2.5 py-1">{t('dev.col.type')}</th>
                          <th className="px-2.5 py-1">{t('dev.common.unit')}</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                        {tpl.tags.map((tg) => (
                          <tr key={tg.key}>
                            <td className="px-2.5 py-1 text-slate-800 dark:text-slate-100 font-semibold">{tg.key}</td>
                            <td className="px-2.5 py-1 text-indigo-700 dark:text-indigo-300">{tg.address}</td>
                            <td className="px-2.5 py-1 text-slate-600 dark:text-slate-300">{tg.dataType}</td>
                            <td className="px-2.5 py-1 text-slate-500 dark:text-slate-400">{tg.unit || '—'}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 pt-2 border-t border-slate-100 dark:border-slate-800">
                <Button
                  variant="primary"
                  size="sm"
                  disabled={!canEngineer}
                  title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                  icon={<Rocket className="w-3.5 h-3.5" />}
                  onClick={() => onCreateChannelFromTemplate(tpl)}
                >
                  {t('dev.tpl.createChannelFrom')}
                </Button>

                <div className="flex items-center gap-1">
                  <button
                    type="button"
                    disabled={!canEngineer}
                    title={!canEngineer ? ROLE_MIN_HINT.engineer : t('dev.tpl.cloneTemplate')}
                    onClick={() => onOpenEditor('create', tpl)}
                    className="inline-flex items-center gap-1 px-2 py-1 text-[11px] font-semibold text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 rounded disabled:opacity-35"
                  >
                    <Copy className="w-3.5 h-3.5" /> {t('dev.tpl.cloneTemplate')}
                  </button>
                  <button
                    type="button"
                    title={t('dev.tpl.exportJson')}
                    aria-label={t('dev.tpl.exportJson')}
                    onClick={() => exportTemplateJson(tpl)}
                    className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 rounded"
                  >
                    <Download className="w-3.5 h-3.5" />
                  </button>
                  {!tpl.builtIn && (
                    <>
                      <button
                        type="button"
                        disabled={!canEngineer}
                        title={!canEngineer ? ROLE_MIN_HINT.engineer : t('dev.tpl.editTemplate')}
                        aria-label={t('dev.tpl.editTemplate')}
                        onClick={() => onOpenEditor('edit', tpl)}
                        className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 rounded disabled:opacity-35"
                      >
                        <Edit2 className="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        disabled={!canEngineer}
                        title={!canEngineer ? ROLE_MIN_HINT.engineer : t('dev.tip.delete')}
                        aria-label={t('dev.tip.delete')}
                        onClick={() => void handleDelete(tpl)}
                        className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-rose-600 dark:hover:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-500/15 rounded disabled:opacity-35"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </>
                  )}
                </div>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

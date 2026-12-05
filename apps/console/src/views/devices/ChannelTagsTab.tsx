import React, { useEffect, useMemo, useState } from 'react';
import { Search, Upload, Download, Plus, Edit2, Trash2, ChevronLeft, ChevronRight, ArrowUp, ArrowDown, ArrowUpDown, Database, Globe, FolderTree, BookMarked, SlidersHorizontal, X } from 'lucide-react';
import type { GatewayTag } from '../../api';
import type { TagValueUpdate } from '../../shared';
import TagValue from '../../components/TagValue';
import { useI18n } from '../../i18n';
import { ROLE_MIN_HINT } from '../../auth';

type TagSortKey = 'name' | 'address' | 'dataType';

export interface ChannelTagsTabProps {
  tags: GatewayTag[];
  liveValues: Record<string, TagValueUpdate>;
  readOnly: boolean;
  canEngineer: boolean;
  isRdbProtocol?: boolean;
  onOpenRdbImporter?: () => void;
  isHttpProtocol?: boolean;
  onOpenHttpImporter?: () => void;
  isOpcuaProtocol?: boolean;
  onOpenOpcuaBrowser?: () => void;
  onOpenApplyTemplate?: () => void;
  onBatchEditTags?: (tagIds: string[]) => void;
  onBatchDeleteTags?: (tagIds: string[]) => void;
  onOpenCsvWizard: () => void;
  onExportCsv: () => void;
  onAddTag: () => void;
  onEditTag: (tag: GatewayTag) => void;
  onDeleteTag: (id: string, name: string) => void;
}

export default function ChannelTagsTab({
  tags,
  liveValues,
  readOnly,
  canEngineer,
  isRdbProtocol = false,
  onOpenRdbImporter,
  isHttpProtocol = false,
  onOpenHttpImporter,
  isOpcuaProtocol = false,
  onOpenOpcuaBrowser,
  onOpenApplyTemplate,
  onBatchEditTags,
  onBatchDeleteTags,
  onOpenCsvWizard,
  onExportCsv,
  onAddTag,
  onEditTag,
  onDeleteTag,
}: ChannelTagsTabProps): React.JSX.Element {
  const { t } = useI18n();
  const [tagSearch, setTagSearch] = useState('');
  const [typeFilter, setTypeFilter] = useState('All');
  const [sort, setSort] = useState<{ key: TagSortKey; dir: 'asc' | 'desc' } | null>(null);
  const [page, setPage] = useState(1);
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set());
  const pageSize = 50;

  useEffect(() => {
    const valid = new Set(tags.map((tg) => tg.id));
    setSelectedIds((prev) => {
      if (prev.size === 0) return prev;
      let changed = false;
      const next = new Set<string>();
      for (const id of prev) {
        if (valid.has(id)) next.add(id);
        else changed = true;
      }
      return changed ? next : prev;
    });
  }, [tags]);

  const filtered = useMemo(() => {
    const q = tagSearch.trim().toLowerCase();
    const list = tags.filter((tag) => {
      if (typeFilter !== 'All' && tag.dataType !== typeFilter) return false;
      if (!q) return true;
      return (
        tag.name.toLowerCase().includes(q) ||
        tag.address.toLowerCase().includes(q) ||
        (tag.description ?? '').toLowerCase().includes(q)
      );
    });
    if (!sort) return list;
    return [...list].sort((a, b) => {
      const cmp = a[sort.key].localeCompare(b[sort.key], undefined, { numeric: true, sensitivity: 'base' });
      return sort.dir === 'asc' ? cmp : -cmp;
    });
  }, [tags, tagSearch, typeFilter, sort]);

  const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const safePage = Math.min(page, totalPages);
  const paged = useMemo(
    () => filtered.slice((safePage - 1) * pageSize, safePage * pageSize),
    [filtered, safePage],
  );

  useEffect(() => {
    setPage(1);
  }, [tagSearch, typeFilter]);

  const types = useMemo(() => ['All', ...new Set(tags.map((tag) => tag.dataType))], [tags]);

  const toggleSort = (key: TagSortKey): void => {
    setSort((prev) => {
      if (!prev || prev.key !== key) return { key, dir: 'asc' };
      if (prev.dir === 'asc') return { key, dir: 'desc' };
      return null;
    });
  };

  const renderSortIcon = (key: TagSortKey): React.JSX.Element => {
    if (sort?.key !== key) return <ArrowUpDown className="w-3 h-3 opacity-45" />;
    return sort.dir === 'asc' ? <ArrowUp className="w-3 h-3 text-indigo-600 dark:text-indigo-400" /> : <ArrowDown className="w-3 h-3 text-indigo-600 dark:text-indigo-400" />;
  };

  const showMultiSelect = !readOnly && Boolean(onBatchEditTags || onBatchDeleteTags);
  const allPageSelected = paged.length > 0 && paged.every((tg) => selectedIds.has(tg.id));
  const toggleSelectPage = (checked: boolean): void => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      for (const tg of paged) {
        if (checked) next.add(tg.id);
        else next.delete(tg.id);
      }
      return next;
    });
  };
  const toggleSelectOne = (id: string, checked: boolean): void => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  };

  return (
    <div className="p-4 md:p-6">
      <div className="flex flex-wrap items-center justify-between gap-3 mb-4">
        <div className="flex flex-wrap items-center gap-2 flex-1 min-w-[220px]">
          <div className="relative w-full sm:w-64">
            <Search className="w-3.5 h-3.5 text-slate-400 absolute left-3 top-2.5" />
            <input
              aria-label={t('dev.tags.searchPlaceholder')}
              placeholder={t('dev.tags.searchPlaceholder')}
              value={tagSearch}
              onChange={(e) => setTagSearch(e.target.value)}
              className="w-full pl-8 pr-3 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-lg text-xs focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
            />
          </div>
          {types.length > 2 && (
            <select
              aria-label={t('dev.col.type')}
              value={typeFilter}
              onChange={(e) => setTypeFilter(e.target.value)}
              className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 rounded-lg text-xs"
            >
              {types.map((tp) => (
                <option key={tp} value={tp}>{tp === 'All' ? t('dev.filter.all') : tp}</option>
              ))}
            </select>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2 shrink-0">
          {!readOnly && isRdbProtocol && onOpenRdbImporter && (
            <button
              type="button"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              onClick={onOpenRdbImporter}
              className="flex items-center px-2.5 py-1.5 text-xs font-bold text-teal-700 dark:text-teal-300 bg-teal-50 dark:bg-teal-500/15 border border-teal-300 dark:border-teal-500/40 rounded-md hover:bg-teal-100 dark:hover:bg-teal-500/25 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
            >
              <Database className="w-3.5 h-3.5 mr-1" /> {t('dev.tags.importRdb')}
            </button>
          )}
          {!readOnly && isHttpProtocol && onOpenHttpImporter && (
            <button
              type="button"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              onClick={onOpenHttpImporter}
              className="flex items-center px-2.5 py-1.5 text-xs font-bold text-sky-700 dark:text-sky-300 bg-sky-50 dark:bg-sky-500/15 border border-sky-300 dark:border-sky-500/40 rounded-md hover:bg-sky-100 dark:hover:bg-sky-500/25 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
            >
              <Globe className="w-3.5 h-3.5 mr-1" /> {t('dev.tags.importHttp')}
            </button>
          )}
          {!readOnly && isOpcuaProtocol && onOpenOpcuaBrowser && (
            <button
              type="button"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              onClick={onOpenOpcuaBrowser}
              className="flex items-center px-2.5 py-1.5 text-xs font-bold text-indigo-700 dark:text-indigo-300 bg-indigo-50 dark:bg-indigo-500/15 border border-indigo-300 dark:border-indigo-500/40 rounded-md hover:bg-indigo-100 dark:hover:bg-indigo-500/25 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
            >
              <FolderTree className="w-3.5 h-3.5 mr-1" /> {t('dev.tags.importOpcua')}
            </button>
          )}
          {!readOnly && onOpenApplyTemplate && (
            <button
              type="button"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              onClick={onOpenApplyTemplate}
              className="flex items-center px-2.5 py-1.5 text-xs font-bold text-violet-700 dark:text-violet-300 bg-violet-50 dark:bg-violet-500/15 border border-violet-300 dark:border-violet-500/40 rounded-md hover:bg-violet-100 dark:hover:bg-violet-500/25 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
            >
              <BookMarked className="w-3.5 h-3.5 mr-1" /> {t('dev.tpl.applyAction')}
            </button>
          )}
          {!readOnly && (
            <button
              type="button"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              onClick={onOpenCsvWizard}
              className="flex items-center px-2.5 py-1.5 text-xs font-bold text-slate-700 dark:text-slate-200 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
            >
              <Upload className="w-3.5 h-3.5 mr-1" /> {t('dev.tags.importCsv')}
            </button>
          )}
          <button
            type="button"
            onClick={onExportCsv}
            className="flex items-center px-2.5 py-1.5 text-xs font-bold text-slate-700 dark:text-slate-200 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md hover:bg-slate-50 dark:hover:bg-slate-700 whitespace-nowrap"
          >
            <Download className="w-3.5 h-3.5 mr-1" /> {t('dev.tags.exportCsv')}
          </button>
          {!readOnly && (
            <button
              type="button"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              onClick={onAddTag}
              className="flex items-center px-3 py-1.5 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
            >
              <Plus className="w-3.5 h-3.5 mr-1" /> {t('dev.tags.addTag')}
            </button>
          )}
        </div>
      </div>

      {showMultiSelect && selectedIds.size > 0 && (
        <div className="mb-3 px-3.5 py-2 rounded-lg bg-indigo-50/90 dark:bg-indigo-500/15 border border-indigo-200 dark:border-indigo-500/35 flex flex-wrap items-center justify-between gap-2 text-xs">
          <span className="font-bold text-indigo-800 dark:text-indigo-200">
            {t('dev.tags.batchSelected', { n: selectedIds.size })}
          </span>
          <div className="flex items-center gap-2 flex-wrap">
            {onBatchEditTags && (
              <button
                type="button"
                disabled={!canEngineer}
                title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                onClick={() => onBatchEditTags(Array.from(selectedIds))}
                className="inline-flex items-center gap-1 px-2.5 py-1 font-bold rounded bg-white dark:bg-slate-900 border border-indigo-300 dark:border-indigo-500/50 text-indigo-700 dark:text-indigo-300 hover:bg-indigo-50 dark:hover:bg-indigo-500/20 disabled:opacity-40"
              >
                <SlidersHorizontal className="w-3 h-3" /> {t('dev.tags.batchEditBtn')}
              </button>
            )}
            {onBatchDeleteTags && (
              <button
                type="button"
                disabled={!canEngineer}
                title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                onClick={() => onBatchDeleteTags(Array.from(selectedIds))}
                className="inline-flex items-center gap-1 px-2.5 py-1 font-bold rounded bg-rose-600 text-white hover:bg-rose-700 disabled:opacity-40"
              >
                <Trash2 className="w-3 h-3" /> {t('dev.tags.batchDeleteBtn')}
              </button>
            )}
            <button
              type="button"
              onClick={() => setSelectedIds(new Set())}
              className="inline-flex items-center gap-1 px-2 py-1 font-semibold text-slate-600 dark:text-slate-300 hover:text-slate-900 dark:hover:text-white"
            >
              <X className="w-3 h-3" /> {t('dev.tags.batchClear')}
            </button>
          </div>
        </div>
      )}

      <div className="overflow-x-auto border border-slate-200 dark:border-slate-800 rounded-lg">
        <table className="w-full min-w-[720px] text-left text-xs">
          <thead>
            <tr className="bg-slate-50 dark:bg-slate-800/60 text-slate-500 dark:text-slate-400 text-[11px] font-bold tracking-wider border-b border-slate-200 dark:border-slate-800">
              {showMultiSelect && (
                <th className="pl-3 pr-1 py-2.5 w-8">
                  <input
                    type="checkbox"
                    aria-label={t('dev.tags.batchSelectAll')}
                    checked={allPageSelected}
                    onChange={(e) => toggleSelectPage(e.target.checked)}
                    className="rounded border-slate-300 text-indigo-600 focus:ring-indigo-500"
                  />
                </th>
              )}
              <th className="px-4 py-2.5">
                <button type="button" onClick={() => toggleSort('name')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.col.name')} {renderSortIcon('name')}
                </button>
              </th>
              <th className="px-4 py-2.5">
                <button type="button" onClick={() => toggleSort('address')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.col.address')} {renderSortIcon('address')}
                </button>
              </th>
              <th className="px-4 py-2.5">
                <button type="button" onClick={() => toggleSort('dataType')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.col.type')} {renderSortIcon('dataType')}
                </button>
              </th>
              <th className="px-4 py-2.5">{t('dev.common.unit')}</th>
              <th className="px-4 py-2.5">{t('dev.col.liveValue')}</th>
              <th className="px-4 py-2.5">{t('dev.col.scale')}</th>
              <th className="px-4 py-2.5 text-right">{t('dev.col.actions')}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
            {paged.map((tag) => {
              const live = liveValues[tag.id];
              const checked = selectedIds.has(tag.id);
              return (
                <tr key={tag.id} className={checked ? 'bg-indigo-50/50 dark:bg-indigo-500/10' : 'hover:bg-slate-50/80 dark:hover:bg-slate-800/50'}>
                  {showMultiSelect && (
                    <td className="pl-3 pr-1 py-2.5">
                      <input
                        type="checkbox"
                        aria-label={tag.name}
                        checked={checked}
                        onChange={(e) => toggleSelectOne(tag.id, e.target.checked)}
                        className="rounded border-slate-300 text-indigo-600 focus:ring-indigo-500"
                      />
                    </td>
                  )}
                  <td className="px-4 py-2.5 font-mono font-bold text-slate-800 dark:text-slate-100">
                    {tag.name}
                    {tag.description && <span className="ml-2 text-[11px] text-slate-500 dark:text-slate-400 font-normal">{tag.description}</span>}
                  </td>
                  <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">{tag.address}</td>
                  <td className="px-4 py-2.5">
                    <span className="px-1.5 py-0.5 bg-slate-100 dark:bg-slate-800 text-slate-700 dark:text-slate-300 rounded text-[11px] font-bold">{tag.dataType}</span>
                  </td>
                  <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">{tag.unit || '—'}</td>
                  <td className="px-4 py-2.5">
                    <TagValue value={live?.value} quality={live?.quality} ts={live?.ts} unit={tag.unit || undefined} />
                  </td>
                  <td className="px-4 py-2.5 font-mono tabular-nums text-slate-600 dark:text-slate-300">
                    ×{tag.scale} {tag.offset !== 0 ? `${tag.offset > 0 ? '+' : ''}${tag.offset}` : ''}
                  </td>
                  <td className="px-4 py-2.5 text-right whitespace-nowrap">
                    {!readOnly && (
                      <>
                        <button
                          type="button"
                          disabled={!canEngineer}
                          onClick={() => onEditTag({ ...tag })}
                          className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 rounded-md hover:bg-indigo-50 dark:hover:bg-indigo-500/15 mr-1 disabled:opacity-35"
                          title={!canEngineer ? ROLE_MIN_HINT.engineer : t('dev.tip.edit')}
                          aria-label={t('dev.tip.edit')}
                        >
                          <Edit2 className="w-3.5 h-3.5" />
                        </button>
                        <button
                          type="button"
                          disabled={!canEngineer}
                          onClick={() => onDeleteTag(tag.id, tag.name)}
                          className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-rose-600 dark:hover:text-rose-400 rounded-md hover:bg-rose-50 dark:hover:bg-rose-500/15 disabled:opacity-35"
                          title={!canEngineer ? ROLE_MIN_HINT.engineer : t('dev.tip.delete')}
                          aria-label={t('dev.tip.delete')}
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
                      </>
                    )}
                  </td>
                </tr>
              );
            })}
            {filtered.length === 0 && (
              <tr>
                <td colSpan={showMultiSelect ? 8 : 7} className="px-4 py-8 text-center text-slate-500 dark:text-slate-400">
                  {t('dev.tags.empty')}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>

      {filtered.length > pageSize && (
        <div className="flex items-center justify-between pt-3 text-xs text-slate-500 dark:text-slate-400">
          <span className="font-mono tabular-nums">
            {t('dev.pagination.total', { n: filtered.length })} · {t('dev.pagination.page', { page: safePage, total: totalPages })}
          </span>
          <div className="flex items-center gap-1">
            <button
              type="button"
              onClick={() => setPage((p) => Math.max(1, p - 1))}
              disabled={safePage <= 1}
              aria-label={t('dev.pagination.previous')}
              className="p-1.5 rounded-md border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <ChevronLeft className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
              disabled={safePage >= totalPages}
              aria-label={t('dev.pagination.next')}
              className="p-1.5 rounded-md border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <ChevronRight className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

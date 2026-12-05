import React from 'react';
import { Search, X, Check, Square, Eye, EyeOff, ChevronLeft, ChevronRight } from 'lucide-react';
import type { GatewayTag } from '../../api';
import type { TagValueUpdate } from '../../shared';
import type { ActiveTagMeta } from './types';
import { useI18n } from '../../i18n';

export interface TagPickerSidebarProps {
  totalTags: number;
  selectedTagIds: string[];
  activeTags: ActiveTagMeta[];
  searchQuery: string;
  onSearchChange: (q: string) => void;
  channels: string[];
  selectedChannelFilter: string;
  onChannelFilterChange: (ch: string) => void;
  chLabel: (id: string) => string;
  filteredCount: number;
  pagedTags: GatewayTag[];
  liveValues: Record<string, TagValueUpdate>;
  tagVisibility: Record<string, boolean>;
  onToggleTag: (id: string) => void;
  onToggleVisibility: (id: string) => void;
  page: number;
  totalPages: number;
  onPageChange: (page: number) => void;
}

export default function TagPickerSidebar({
  totalTags,
  selectedTagIds,
  activeTags,
  searchQuery,
  onSearchChange,
  channels,
  selectedChannelFilter,
  onChannelFilterChange,
  chLabel,
  filteredCount,
  pagedTags,
  liveValues,
  tagVisibility,
  onToggleTag,
  onToggleVisibility,
  page,
  totalPages,
  onPageChange,
}: TagPickerSidebarProps): React.JSX.Element {
  const { t } = useI18n();

  return (
    <div className="lg:col-span-4 bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm flex flex-col overflow-hidden">
      <div className="p-4 border-b border-slate-100 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/50">
        <div className="flex items-center justify-between mb-2.5 gap-2">
          <div className="flex items-center gap-1.5 font-bold text-slate-800 dark:text-slate-100 text-sm">
            <Search className="w-4 h-4 text-indigo-600 dark:text-indigo-400 shrink-0" />
            <span>{t('hist.selector.title', { sel: selectedTagIds.length, total: totalTags })}</span>
          </div>
          <span className="text-[11px] font-bold px-2 py-0.5 rounded-full bg-indigo-100 dark:bg-indigo-500/20 text-indigo-700 dark:text-indigo-300 shrink-0">
            {t('hist.selector.max8')}
          </span>
        </div>

        {/* Search Input */}
        <div className="relative mb-2.5">
          <Search className="w-3.5 h-3.5 text-slate-400 absolute left-3 top-2.5" />
          <input
            type="text"
            aria-label={t('hist.selector.placeholder')}
            placeholder={t('hist.selector.placeholder')}
            value={searchQuery}
            onChange={(e) => onSearchChange(e.target.value)}
            className="w-full pl-8 pr-7 py-1.5 border border-slate-300 dark:border-slate-700 rounded-lg text-xs bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
          />
          {searchQuery && (
            <button
              type="button"
              aria-label="Clear search"
              onClick={() => onSearchChange('')}
              className="absolute right-2 top-2 text-slate-400 hover:text-slate-600 dark:hover:text-slate-200"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          )}
        </div>

        {/* Channel filter chips */}
        <div className="flex items-center gap-1 overflow-x-auto pb-1 text-[11px] fb-scroll-subtle">
          {channels.map((channel) => (
            <button
              key={channel}
              type="button"
              onClick={() => onChannelFilterChange(channel)}
              className={`px-2 py-0.5 rounded whitespace-nowrap font-medium transition-colors ${
                selectedChannelFilter === channel
                  ? 'bg-indigo-600 text-white'
                  : 'bg-white dark:bg-slate-800 text-slate-600 dark:text-slate-300 border border-slate-200 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-700'
              }`}
            >
              {channel === 'All' ? t('hist.selector.allChannels') : chLabel(channel)}
            </button>
          ))}
        </div>
      </div>

      {/* Tags List (keyboard accessible buttons) */}
      <div className="flex-1 overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800 max-h-[460px]">
        {filteredCount === 0 ? (
          <div className="p-8 text-center text-slate-500 dark:text-slate-400 text-xs">{t('hist.selector.noMatch')}</div>
        ) : (
          pagedTags.map((tag) => {
            const isSelected = selectedTagIds.includes(tag.id);
            const tagColor = activeTags.find((at) => at.id === tag.id)?.color;
            const isVisible = tagVisibility[tag.id] !== false;

            return (
              <div
                key={tag.id}
                className={`p-3 flex items-center justify-between gap-2 transition-colors ${
                  isSelected ? 'bg-indigo-50/40 dark:bg-indigo-500/10' : 'hover:bg-slate-50 dark:hover:bg-slate-800/50'
                }`}
              >
                <button
                  type="button"
                  aria-pressed={isSelected}
                  onClick={() => onToggleTag(tag.id)}
                  className="flex items-center gap-2.5 flex-1 min-w-0 text-left focus:outline-none focus:ring-2 focus:ring-indigo-500/30 rounded"
                >
                  <div className="shrink-0">
                    {isSelected ? (
                      <div
                        className="w-4 h-4 rounded flex items-center justify-center text-white"
                        style={{ backgroundColor: tagColor }}
                      >
                        <Check className="w-3 h-3 stroke-[3]" />
                      </div>
                    ) : (
                      <Square className="w-4 h-4 text-slate-400 dark:text-slate-500" />
                    )}
                  </div>
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className="font-bold text-xs text-slate-800 dark:text-slate-100 truncate">{tag.name}</span>
                      {liveValues[tag.id] !== undefined && (
                        <span className="text-[11px] font-mono tabular-nums text-indigo-600 dark:text-indigo-400 font-semibold">
                          ({typeof liveValues[tag.id].value === 'number' ? (liveValues[tag.id].value as number).toFixed(2) : String(liveValues[tag.id].value)})
                        </span>
                      )}
                    </div>
                    <div className="text-[11px] text-slate-500 dark:text-slate-400 truncate">
                      {chLabel(tag.channelId)} · {tag.dataType}
                    </div>
                  </div>
                </button>

                {isSelected && (
                  <button
                    type="button"
                    onClick={() => onToggleVisibility(tag.id)}
                    className="p-1 text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 rounded transition-colors shrink-0"
                    title={isVisible ? t('hist.selector.hide') : t('hist.selector.show')}
                    aria-label={isVisible ? t('hist.selector.hide') : t('hist.selector.show')}
                  >
                    {isVisible ? <Eye className="w-3.5 h-3.5 text-indigo-600 dark:text-indigo-400" /> : <EyeOff className="w-3.5 h-3.5 text-slate-400" />}
                  </button>
                )}
              </div>
            );
          })
        )}
      </div>

      {/* Pagination */}
      <div className="px-3 py-2 border-t border-slate-100 dark:border-slate-800 bg-white dark:bg-slate-900 flex items-center justify-between text-[11px]">
        <span className="font-mono tabular-nums text-slate-500 dark:text-slate-400">
          {t('hist.pagination', { n: filteredCount, page: page + 1, total: totalPages })}
        </span>
        <div className="flex items-center gap-1">
          <button
            type="button"
            aria-label={t('dev.pagination.previous')}
            onClick={() => onPageChange(page - 1)}
            disabled={page === 0}
            className="p-1 border border-slate-200 dark:border-slate-700 rounded hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <ChevronLeft className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            aria-label={t('dev.pagination.next')}
            onClick={() => onPageChange(page + 1)}
            disabled={page >= totalPages - 1}
            className="p-1 border border-slate-200 dark:border-slate-700 rounded hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <ChevronRight className="w-3.5 h-3.5" />
          </button>
        </div>
      </div>

      {/* Active tags badges summary */}
      <div className="p-3 border-t border-slate-100 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/40 flex flex-wrap gap-1.5 max-h-24 overflow-y-auto">
        {activeTags.map((tag) => (
          <span
            key={tag.id}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11px] font-bold text-white shadow-xs"
            style={{ backgroundColor: tag.color }}
          >
            <span className="truncate max-w-[120px]">{tag.name}</span>
            <button
              type="button"
              onClick={() => onToggleTag(tag.id)}
              className="hover:opacity-80"
              title={t('hist.badge.remove')}
              aria-label={`${t('hist.badge.remove')} ${tag.name}`}
            >
              <X className="w-3 h-3" />
            </button>
          </span>
        ))}
      </div>
    </div>
  );
}

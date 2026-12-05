import React, { useMemo, useState } from 'react';
import { Network, Search, Eye, Edit2, Trash2, ChevronLeft, ChevronRight, ArrowUp, ArrowDown, ArrowUpDown } from 'lucide-react';
import { PROTOCOL_CONFIGS, type Protocol } from '../../shared';
import type { GatewayChannel, GatewayTag } from '../../api';
import { useI18n } from '../../i18n';
import { ROLE_MIN_HINT } from '../../auth';

const PROTOCOL_CAT_KEYS: Record<string, string> = {
  'PLC & Fieldbus': 'dev.cat.plc',
  'Open Standard': 'dev.cat.open',
  'IIoT & Cloud': 'dev.cat.iiot',
  'Building & Power': 'dev.cat.building',
};

type SortKey = 'name' | 'protocol' | 'host' | 'tags' | 'status';

export interface ChannelListProps {
  channels: GatewayChannel[];
  tags: GatewayTag[];
  selectedId: string | null;
  statusOf: (id: string) => string;
  channelSearch: string;
  onSearchChange: (q: string) => void;
  protocolFilter: string;
  onProtocolFilterChange: (chip: string) => void;
  channelPage: number;
  onPageChange: (page: number) => void;
  canEngineer: boolean;
  canAdmin: boolean;
  onOpenRoute: (id: string, mode: 'view' | 'edit') => void;
  onRemoveChannel: (channel: GatewayChannel) => void;
}

export default function ChannelList({
  channels,
  tags,
  selectedId,
  statusOf,
  channelSearch,
  onSearchChange,
  protocolFilter,
  onProtocolFilterChange,
  channelPage,
  onPageChange,
  canEngineer,
  canAdmin,
  onOpenRoute,
  onRemoveChannel,
}: ChannelListProps): React.JSX.Element {
  const { t } = useI18n();
  const [sort, setSort] = useState<{ key: SortKey; dir: 'asc' | 'desc' } | null>(null);

  const tagCountByChannel = useMemo(() => {
    const map = new Map<string, number>();
    for (const tag of tags) map.set(tag.channelId, (map.get(tag.channelId) ?? 0) + 1);
    return map;
  }, [tags]);

  const filterChips = useMemo(
    () => ['All', ...new Set(channels.map((c) => PROTOCOL_CONFIGS[c.protocol as Protocol]?.category ?? c.protocol))],
    [channels],
  );

  const filteredChannels = useMemo(() => {
    const query = channelSearch.trim().toLowerCase();
    const list = channels.filter((c) => {
      const matchesProtocol =
        protocolFilter === 'All' ||
        PROTOCOL_CONFIGS[c.protocol as Protocol]?.category === protocolFilter ||
        c.protocol === protocolFilter;
      if (!matchesProtocol) return false;
      if (!query) return true;
      return [c.name, c.id, c.protocol, c.host, String(c.port)].some((value) => value.toLowerCase().includes(query));
    });
    if (!sort) return list;
    return [...list].sort((a, b) => {
      let cmp = 0;
      if (sort.key === 'tags') {
        cmp = (tagCountByChannel.get(a.id) ?? 0) - (tagCountByChannel.get(b.id) ?? 0);
      } else if (sort.key === 'status') {
        cmp = statusOf(a.id).localeCompare(statusOf(b.id));
      } else {
        cmp = a[sort.key].localeCompare(b[sort.key], undefined, { numeric: true, sensitivity: 'base' });
      }
      return sort.dir === 'asc' ? cmp : -cmp;
    });
  }, [channels, channelSearch, protocolFilter, sort, tagCountByChannel, statusOf]);

  const pageSize = 10;
  const totalPages = Math.max(1, Math.ceil(filteredChannels.length / pageSize));
  const safePage = Math.min(channelPage, totalPages);
  const pagedChannels = useMemo(
    () => filteredChannels.slice((safePage - 1) * pageSize, safePage * pageSize),
    [filteredChannels, safePage],
  );

  const toggleSort = (key: SortKey): void => {
    setSort((prev) => {
      if (!prev || prev.key !== key) return { key, dir: 'asc' };
      if (prev.dir === 'asc') return { key, dir: 'desc' };
      return null;
    });
  };

  const renderSortIcon = (key: SortKey): React.JSX.Element => {
    if (sort?.key !== key) return <ArrowUpDown className="w-3 h-3 opacity-45" />;
    return sort.dir === 'asc' ? <ArrowUp className="w-3 h-3 text-indigo-600 dark:text-indigo-400" /> : <ArrowDown className="w-3 h-3 text-indigo-600 dark:text-indigo-400" />;
  };

  return (
    <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
      <div className="p-4 border-b border-slate-100 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/50 space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="font-bold text-slate-800 dark:text-slate-100 text-sm flex items-center gap-1.5">
            <Network className="w-4 h-4 text-indigo-600 dark:text-indigo-400" /> {t('dev.channelList', { n: channels.length })}
          </span>
          <div className="relative w-full sm:w-64">
            <Search className="w-3.5 h-3.5 text-slate-400 absolute left-3 top-2.5" />
            <input
              value={channelSearch}
              onChange={(e) => onSearchChange(e.target.value)}
              placeholder={t('dev.searchChannels')}
              aria-label={t('dev.searchChannels')}
              className="w-full pl-8 pr-3 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
            />
          </div>
        </div>
        <div className="flex items-center justify-between gap-3">
          <div className="flex items-center gap-1 overflow-x-auto pb-1 text-[11px]">
            {filterChips.map((chip) => (
              <button
                key={chip}
                type="button"
                onClick={() => onProtocolFilterChange(chip)}
                className={`px-2.5 py-0.5 rounded whitespace-nowrap font-medium transition-colors ${
                  protocolFilter === chip
                    ? 'bg-indigo-600 text-white'
                    : 'bg-white dark:bg-slate-800 text-slate-600 dark:text-slate-300 border border-slate-200 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-700'
                }`}
              >
                {chip === 'All' ? t('dev.filter.all') : PROTOCOL_CAT_KEYS[chip] ? t(PROTOCOL_CAT_KEYS[chip]) : chip}
              </button>
            ))}
          </div>
          <span className="text-[11px] text-slate-500 dark:text-slate-400 whitespace-nowrap font-mono tabular-nums">
            {t('dev.pagination.total', { n: filteredChannels.length })}
          </span>
        </div>
      </div>

      <div className="overflow-x-auto">
        <table className="w-full min-w-[760px] text-left text-xs">
          <thead>
            <tr className="bg-slate-50 dark:bg-slate-800/60 text-slate-500 dark:text-slate-400 text-[11px] font-bold tracking-wider border-b border-slate-200 dark:border-slate-800">
              <th className="px-4 py-3">
                <button type="button" onClick={() => toggleSort('name')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.col.channelName')} {renderSortIcon('name')}
                </button>
              </th>
              <th className="px-4 py-3">
                <button type="button" onClick={() => toggleSort('protocol')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.field.protocol')} {renderSortIcon('protocol')}
                </button>
              </th>
              <th className="px-4 py-3">
                <button type="button" onClick={() => toggleSort('host')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.field.hostAddress')} {renderSortIcon('host')}
                </button>
              </th>
              <th className="px-4 py-3">{t('dev.common.port')}</th>
              <th className="px-4 py-3">
                <button type="button" onClick={() => toggleSort('tags')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.col.tags')} {renderSortIcon('tags')}
                </button>
              </th>
              <th className="px-4 py-3">
                <button type="button" onClick={() => toggleSort('status')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                  {t('dev.col.status')} {renderSortIcon('status')}
                </button>
              </th>
              <th className="px-4 py-3 text-right">{t('dev.col.actions')}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
            {pagedChannels.map((channel) => {
              const cMeta = PROTOCOL_CONFIGS[channel.protocol as Protocol];
              const st = statusOf(channel.id);
              const isSelected = channel.id === selectedId;
              const tagCount = tagCountByChannel.get(channel.id) ?? 0;
              const statusLabel =
                st === 'online'
                  ? t('dev.status.online')
                  : st === 'connecting'
                    ? t('dev.status.connecting')
                    : st === 'disabled'
                      ? t('dev.status.disabled')
                      : t('dev.status.offline');
              return (
                <tr key={channel.id} className={isSelected ? 'bg-indigo-50/60 dark:bg-indigo-500/10' : 'hover:bg-slate-50/80 dark:hover:bg-slate-800/50'}>
                  <td className="px-4 py-3">
                    <button
                      type="button"
                      onClick={() => onOpenRoute(channel.id, 'view')}
                      className="font-bold text-slate-800 dark:text-slate-100 hover:text-indigo-600 dark:hover:text-indigo-400 text-left"
                    >
                      {channel.name}
                    </button>
                    <div className="text-[11px] text-slate-500 dark:text-slate-400 font-mono mt-0.5">{channel.id}</div>
                  </td>
                  <td className="px-4 py-3">
                    <span className={`px-1.5 py-0.5 rounded text-[11px] font-bold border ${cMeta?.color ?? ''}`}>{channel.protocol}</span>
                  </td>
                  <td
                    className="px-4 py-3 font-mono text-slate-600 dark:text-slate-300 max-w-[260px] truncate"
                    title={
                      channel.protocol === 'SQL / RDB' && channel.params?.dbEngine === 'sqlite'
                        ? String(channel.params?.filePath || channel.host)
                        : channel.protocol === 'HTTP / REST API' && channel.params?.mode === 'webhook'
                          ? `/api/ingest/http/${channel.id}`
                          : channel.protocol === 'HTTP / REST API' && channel.params?.baseUrl
                            ? String(channel.params.baseUrl)
                            : channel.host
                    }
                  >
                    {channel.protocol === 'SQL / RDB' && channel.params?.dbEngine === 'sqlite'
                      ? String(channel.params?.filePath || channel.host)
                      : channel.protocol === 'HTTP / REST API' && channel.params?.mode === 'webhook'
                        ? `/api/ingest/http/${channel.id}`
                        : channel.protocol === 'HTTP / REST API' && channel.params?.baseUrl
                          ? String(channel.params.baseUrl)
                          : channel.host}
                  </td>
                  <td className="px-4 py-3 font-mono tabular-nums text-slate-600 dark:text-slate-300">
                    {channel.protocol === 'SQL / RDB' && channel.params?.dbEngine === 'sqlite'
                      ? 'SQLite'
                      : channel.protocol === 'HTTP / REST API' && channel.params?.mode === 'webhook'
                        ? 'Webhook'
                        : channel.port}
                  </td>
                  <td className="px-4 py-3 font-mono tabular-nums text-slate-600 dark:text-slate-300">{t('dev.tagCount', { n: tagCount })}</td>
                  <td className="px-4 py-3">
                    <span className="flex items-center gap-1.5 font-semibold">
                      <span
                        className={`w-1.5 h-1.5 rounded-full ${
                          st === 'online' ? 'bg-emerald-500' : st === 'connecting' ? 'bg-amber-400 animate-pulse' : st === 'disabled' ? 'bg-slate-400' : 'bg-rose-500'
                        }`}
                      />
                      <span
                        className={
                          st === 'online'
                            ? 'text-emerald-600 dark:text-emerald-400'
                            : st === 'offline' || st === 'error'
                              ? 'text-rose-600 dark:text-rose-400'
                              : 'text-slate-500 dark:text-slate-400'
                        }
                      >
                        {statusLabel}
                      </span>
                    </span>
                  </td>
                  <td className="px-4 py-3 text-right whitespace-nowrap">
                    <button
                      type="button"
                      onClick={() => onOpenRoute(channel.id, 'view')}
                      className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-100 hover:bg-slate-100 dark:hover:bg-slate-800 rounded-md mr-1"
                      title={t('dev.tip.view')}
                      aria-label={t('dev.tip.view')}
                    >
                      <Eye className="w-3.5 h-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => onOpenRoute(channel.id, 'edit')}
                      disabled={!canEngineer}
                      className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 rounded-md mr-1 disabled:opacity-35 disabled:cursor-not-allowed"
                      title={!canEngineer ? ROLE_MIN_HINT.engineer : t('dev.tip.edit')}
                      aria-label={t('dev.tip.edit')}
                    >
                      <Edit2 className="w-3.5 h-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => onRemoveChannel(channel)}
                      disabled={!canAdmin}
                      className="p-1.5 text-slate-500 dark:text-slate-400 hover:text-rose-600 dark:hover:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-500/15 rounded-md disabled:opacity-35 disabled:cursor-not-allowed"
                      title={!canAdmin ? ROLE_MIN_HINT.admin : t('dev.tip.deleteChannel')}
                      aria-label={t('dev.tip.deleteChannel')}
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </td>
                </tr>
              );
            })}
            {filteredChannels.length === 0 && (
              <tr>
                <td colSpan={7} className="px-4 py-10 text-center text-slate-500 dark:text-slate-400">
                  {t('dev.noChannelsFound')}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>

      <div className="flex items-center justify-between border-t border-slate-100 dark:border-slate-800 px-4 py-3 text-xs text-slate-500 dark:text-slate-400">
        <span className="font-mono tabular-nums">{t('dev.pagination.page', { page: safePage, total: totalPages })}</span>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => onPageChange(Math.max(1, safePage - 1))}
            disabled={safePage <= 1}
            aria-label={t('dev.pagination.previous')}
            className="p-1.5 rounded-md border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40 disabled:cursor-not-allowed"
          >
            <ChevronLeft className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            onClick={() => onPageChange(Math.min(totalPages, safePage + 1))}
            disabled={safePage >= totalPages}
            aria-label={t('dev.pagination.next')}
            className="p-1.5 rounded-md border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40 disabled:cursor-not-allowed"
          >
            <ChevronRight className="w-3.5 h-3.5" />
          </button>
        </div>
      </div>
    </div>
  );
}

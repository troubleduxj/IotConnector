export type TimePreset = '15m' | '1h' | '6h' | '24h' | '7d' | '30d' | 'custom';
export type ScalingMode = 'raw' | 'normalized' | 'dual';
export type CurveType = 'monotone' | 'linear' | 'step';

export interface ActiveTagMeta {
  id: string;
  name: string;
  channel: string;
  dataType: string;
  unit: string;
  color: string;
}

export interface DataPoint {
  timestamp: string;
  epoch: number;
  [key: string]: number | string;
}

export interface TagStat {
  tagId: string;
  name: string;
  unit: string;
  color: string;
  min: number;
  max: number;
  avg: number;
  current: number;
  stdDev: number;
  count: number;
  quality: 'Good' | 'Uncertain' | 'Bad' | 'NoData';
  outOfRange?: string;
  isBool?: boolean;
}

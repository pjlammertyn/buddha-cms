import { signal } from '@lit-labs/signals';

export interface PagefindResultData {
  url: string;
  meta?: { title?: string; type?: string; type_label?: string; [key: string]: unknown };
  filters?: Record<string, string[]>;
  excerpt?: string;
  sub_results?: unknown[];
}

export const searchQuerySignal = signal<string>('');
export const searchResultsSignal = signal<PagefindResultData[]>([]);
export const searchTotalResultsSignal = signal<number>(0);
export const searchLoadingSignal = signal<boolean>(false);
export const searchSearchedSignal = signal<boolean>(false);
export const searchPagefindAvailableSignal = signal<boolean>(true);

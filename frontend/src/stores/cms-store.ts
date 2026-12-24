import { signal } from '@lit-labs/signals';

export interface SelectOption {
  label?: string;
  labels?: Record<string, string>;
  value: string;
  route?: string;
}

export interface ContentBlock {
  type: string;
  heading?: string;
  subheading?: string;
  body?: string;
}

export interface ListEditorColumn {
  key: string;
  label?: string;
  labels?: Record<string, string>;
  placeholder?: string;
  placeholders?: Record<string, string>;
  kind?: string;
  multiline?: boolean;
  options?: string[];
}

export interface ListEditorConfig {
  row_sep: string;
  col_sep: string;
  columns: ListEditorColumn[];
}

export interface SchemaField {
  name: string;
  label?: string;
  labels?: Record<string, string>;
  type: 'text' | 'textarea' | 'boolean' | 'radio' | 'select' | 'multiselect' | 'image' | 'file' | 'media' | 'markdown' | 'blocks' | 'component' | 'page_link';
  component?: string;
  components?: string[];
  required?: boolean;
  placeholder?: string;
  placeholders?: Record<string, string>;
  relation?: string;
  options?: SelectOption[];
  list_editor?: ListEditorConfig;
}

export interface ComponentSchema {
  name: string;
  label?: string;
  labels?: Record<string, string>;
  description?: string;
  descriptions?: Record<string, string>;
  fields: SchemaField[];
}

export interface Schema {
  name: string;
  label?: string;
  labels?: Record<string, string>;
  description?: string;
  descriptions?: Record<string, string>;
  folder: string;
  singleton?: boolean;
  file?: string;
  can_write?: boolean;
  components?: string[];
  fields: SchemaField[];
}

export interface AuthState {
  enabled: boolean;
  authenticated: boolean;
  user?: {
    sub: string;
    name?: string;
    email?: string;
  };
  login_url?: string;
  logout_url?: string;
}

export interface DiffFile {
  path: string;
  status: string;
  additions: number;
  deletions: number;
  patch: string;
}

export interface BranchDiff {
  base_branch: string;
  head_branch: string;
  ahead_by: number;
  files: DiffFile[];
}

export interface PublishSchedule {
  active: boolean;
  status?: 'scheduled' | 'failed' | '';
  publish_at?: string;
  title?: string;
  body?: string;
  scheduled_by?: string;
  scheduled_name?: string;
  scheduled_at?: string;
  last_attempt_at?: string;
  last_error?: string;
}

export const schemasSignal = signal<Schema[]>([]);
export const componentsSignal = signal<ComponentSchema[]>([]);
export const componentTemplatesSignal = signal<Record<string, string>>({});
export const entitiesByTypeSignal = signal<Record<string, SelectOption[]>>({});
export const languagesSignal = signal<string[]>(['nl', 'fr', 'en']);
export const defaultLanguageSignal = signal<string>('nl');
export const linkablePagesSignal = signal<SelectOption[]>([]);
export const diffSignal = signal<BranchDiff | null>(null);
export const publishScheduleSignal = signal<PublishSchedule | null>(null);
export const authSignal = signal<AuthState | null>(null);
export const cmsRefreshCounter = signal(0);

export async function refreshAuth(): Promise<void> {
  const res = await fetch('/api/auth/me');
  if (!res.ok) return;
  authSignal.set(await res.json());
}

export async function refreshSchemas(): Promise<void> {
  const res = await fetch('/api/cms/schemas');
  if (!res.ok) return;
  const data = await res.json();
  schemasSignal.set(data.schemas ?? []);
  componentsSignal.set(data.components ?? []);
  componentTemplatesSignal.set(data.component_templates ?? {});
  entitiesByTypeSignal.set(data.entities ?? {});
  if (Array.isArray(data.languages) && data.languages.length > 0) {
    languagesSignal.set(data.languages);
  }
  if (data.default_language) {
    defaultLanguageSignal.set(data.default_language);
  }
  linkablePagesSignal.set(data.links ?? []);
}

export async function refreshDiff(): Promise<void> {
  const res = await fetch('/api/review/diff');
  if (!res.ok) return;
  const data = await res.json();
  diffSignal.set(data);
}

export async function refreshPublishSchedule(): Promise<void> {
  const res = await fetch('/api/review/schedule');
  if (!res.ok) return;
  const data = await res.json();
  publishScheduleSignal.set(data);
}

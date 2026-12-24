export interface AdminFileItem {
  name: string;
  path: string;
  css_path?: string;
  label?: string;
  labels?: Record<string, string>;
  detail_template?: string;
  overview_template?: string;
  content: string;
  css_content?: string;
  sha?: string;
  css_sha?: string;
  read_only?: boolean;
}

export interface AdminComponentBundle {
  name: string;
  scope: 'site' | 'widget' | 'builtin';
  root_dir?: string;
  has_override?: boolean;
  files: AdminFileItem[];
}

export interface ValidationIssue {
  line: number;
  message: string;
  schema?: string;
  field?: string;
}

export interface ValidationState {
  ok: boolean;
  error?: string;
  line?: number;
  phase?: string;
  issues?: ValidationIssue[];
}

export interface DraggableSnippet {
  label: string;
  type: string;
  snippet: string;
}

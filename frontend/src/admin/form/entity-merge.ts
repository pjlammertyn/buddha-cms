export interface EntitySnapshot {
  frontmatter: Record<string, unknown>;
  body: string;
}

export interface FieldConflict {
  field: string;
  base: unknown;
  local: unknown;
  remote: unknown;
}

export interface ThreeWayMergeResult {
  frontmatter: Record<string, unknown>;
  body: string;
  autoMergedFields: string[];
  conflicts: FieldConflict[];
}

export function cloneValue<T>(val: T): T {
  if (val === null || val === undefined || typeof val !== 'object') {
    return val;
  }
  if (Array.isArray(val)) {
    return val.map((item) => cloneValue(item)) as unknown as T;
  }
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(val as Record<string, unknown>)) {
    out[k] = cloneValue(v);
  }
  return out as T;
}

export function deepEqual(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (a === null || b === null || a === undefined || b === undefined) {
    return a === b;
  }
  if (typeof a !== typeof b) return false;
  if (typeof a !== 'object') return false;
  if (Array.isArray(a) || Array.isArray(b)) {
    if (!Array.isArray(a) || !Array.isArray(b)) return false;
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) {
      if (!deepEqual(a[i], b[i])) return false;
    }
    return true;
  }
  const aObj = a as Record<string, unknown>;
  const bObj = b as Record<string, unknown>;
  const aKeys = Object.keys(aObj);
  const bKeys = Object.keys(bObj);
  if (aKeys.length !== bKeys.length) return false;
  for (const k of aKeys) {
    if (!Object.prototype.hasOwnProperty.call(bObj, k)) return false;
    if (!deepEqual(aObj[k], bObj[k])) return false;
  }
  return true;
}

/**
 * Performs a 3-way field-level merge of an entity's frontmatter and markdown body.
 * Non-overlapping remote edits are automatically applied while preserving local edits.
 * On overlapping edits to the same field, local content is kept so nothing typed is lost,
 * and the field is reported in `conflicts`.
 */
export function mergeEntityThreeWay(
  base: EntitySnapshot,
  local: EntitySnapshot,
  remote: EntitySnapshot,
): ThreeWayMergeResult {
  const mergedFrontmatter: Record<string, unknown> = {};
  const autoMergedFields: string[] = [];
  const conflicts: FieldConflict[] = [];

  const keys = new Set<string>([
    ...Object.keys(base.frontmatter || {}),
    ...Object.keys(local.frontmatter || {}),
    ...Object.keys(remote.frontmatter || {}),
  ]);

  for (const key of keys) {
    const baseVal = base.frontmatter?.[key];
    const localVal = local.frontmatter?.[key];
    const remoteVal = remote.frontmatter?.[key];

    const localUnchanged = deepEqual(localVal, baseVal);
    const remoteUnchanged = deepEqual(remoteVal, baseVal);

    if (localUnchanged) {
      if (!remoteUnchanged) {
        autoMergedFields.push(key);
      }
      if (remoteVal !== undefined) {
        mergedFrontmatter[key] = cloneValue(remoteVal);
      }
    } else if (remoteUnchanged || deepEqual(localVal, remoteVal)) {
      if (localVal !== undefined) {
        mergedFrontmatter[key] = cloneValue(localVal);
      }
    } else {
      // Both changed this field differently: preserve local typing and report conflict.
      if (localVal !== undefined) {
        mergedFrontmatter[key] = cloneValue(localVal);
      }
      conflicts.push({
        field: key,
        base: cloneValue(baseVal),
        local: cloneValue(localVal),
        remote: cloneValue(remoteVal),
      });
    }
  }

  let mergedBody = local.body;
  const bodyLocalUnchanged = local.body === base.body;
  const bodyRemoteUnchanged = remote.body === base.body;
  if (bodyLocalUnchanged) {
    if (!bodyRemoteUnchanged) {
      autoMergedFields.push('body');
    }
    mergedBody = remote.body;
  } else if (!bodyRemoteUnchanged && local.body !== remote.body) {
    conflicts.push({
      field: 'body',
      base: base.body,
      local: local.body,
      remote: remote.body,
    });
  }

  return {
    frontmatter: mergedFrontmatter,
    body: mergedBody,
    autoMergedFields,
    conflicts,
  };
}

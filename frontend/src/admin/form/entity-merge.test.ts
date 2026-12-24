import { describe, expect, it } from 'vitest';
import { deepEqual, mergeEntityThreeWay } from './entity-merge';

describe('mergeEntityThreeWay', () => {
  it('auto-merges non-overlapping frontmatter and body edits cleanly', () => {
    const base = {
      frontmatter: { title: 'Home', seo_title: 'Old SEO', tags: ['a'] },
      body: 'Original body',
    };
    const local = {
      frontmatter: { title: 'Home', seo_title: 'Old SEO', tags: ['a', 'b'] },
      body: 'Local body edit',
    };
    const remote = {
      frontmatter: { title: 'Home (Remote)', seo_title: 'New SEO', tags: ['a'] },
      body: 'Original body',
    };

    const result = mergeEntityThreeWay(base, local, remote);
    expect(result.conflicts).toHaveLength(0);
    expect(result.autoMergedFields.sort()).toEqual(['seo_title', 'title']);
    expect(result.frontmatter).toEqual({
      title: 'Home (Remote)',
      seo_title: 'New SEO',
      tags: ['a', 'b'],
    });
    expect(result.body).toBe('Local body edit');
  });

  it('auto-merges remote body when local only edited frontmatter', () => {
    const base = { frontmatter: { title: 'Start' }, body: 'Base body' };
    const local = { frontmatter: { title: 'Local title' }, body: 'Base body' };
    const remote = { frontmatter: { title: 'Start' }, body: 'Remote body' };

    const result = mergeEntityThreeWay(base, local, remote);
    expect(result.conflicts).toHaveLength(0);
    expect(result.autoMergedFields).toEqual(['body']);
    expect(result.frontmatter.title).toBe('Local title');
    expect(result.body).toBe('Remote body');
  });

  it('reports overlapping field and body conflicts while keeping local edits', () => {
    const base = { frontmatter: { title: 'Base', meta: { a: 1 } }, body: 'Base body' };
    const local = { frontmatter: { title: 'Local', meta: { a: 2 } }, body: 'Local body' };
    const remote = { frontmatter: { title: 'Remote', meta: { a: 3 } }, body: 'Remote body' };

    const result = mergeEntityThreeWay(base, local, remote);
    expect(result.conflicts.map((c) => c.field).sort()).toEqual(['body', 'meta', 'title']);
    expect(result.frontmatter.title).toBe('Local');
    expect(result.frontmatter.meta).toEqual({ a: 2 });
    expect(result.body).toBe('Local body');
  });

  it('does not conflict when both editors made the exact same change', () => {
    const base = { frontmatter: { title: 'Base' }, body: 'Old' };
    const local = { frontmatter: { title: 'Same' }, body: 'Same body' };
    const remote = { frontmatter: { title: 'Same' }, body: 'Same body' };

    const result = mergeEntityThreeWay(base, local, remote);
    expect(result.conflicts).toHaveLength(0);
    expect(result.frontmatter.title).toBe('Same');
    expect(result.body).toBe('Same body');
  });

  it('compares nested objects and arrays via deepEqual', () => {
    expect(deepEqual({ a: [1, { b: 2 }] }, { a: [1, { b: 2 }] })).toBe(true);
    expect(deepEqual({ a: [1, { b: 2 }] }, { a: [1, { b: 3 }] })).toBe(false);
  });
});

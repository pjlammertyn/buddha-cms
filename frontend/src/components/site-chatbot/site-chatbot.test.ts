import { describe, expect, it } from 'vitest';
import { safeSourceUrl } from './site-chatbot';
import { resolveMediaVideo } from '../cms-video/cms-video';

describe('frontend URL sanitization hardening', () => {
  it('safeSourceUrl rejects protocol-relative and backslash-prefixed paths', () => {
    expect(safeSourceUrl('/nl/contact/')).toBe('/nl/contact/');
    expect(safeSourceUrl('https://example.com/page')).toBe('https://example.com/page');
    expect(safeSourceUrl('http://example.com/page')).toBe('http://example.com/page');

    expect(safeSourceUrl('//evil.example/x')).toBe('#');
    expect(safeSourceUrl('/\\evil.example/x')).toBe('#');
    expect(safeSourceUrl('javascript:alert(1)')).toBe('#');
    expect(safeSourceUrl('data:text/html,<script>alert(1)</script>')).toBe('#');
    expect(safeSourceUrl('')).toBe('#');
  });

  it('resolveMediaVideo rejects protocol-relative and backslash-prefixed paths', () => {
    expect(resolveMediaVideo('/static/media_lib/clip/video.mp4')).toEqual({
      src: '/static/media_lib/clip/video.mp4',
      mime: 'video/mp4',
    });
    expect(resolveMediaVideo('https://cdn.example.com/clip.webm')).toEqual({
      src: 'https://cdn.example.com/clip.webm',
      mime: 'video/webm',
    });

    expect(resolveMediaVideo('//evil.example/clip.mp4')).toBeNull();
    expect(resolveMediaVideo('/\\evil.example/clip.mp4')).toBeNull();
    expect(resolveMediaVideo('http://cdn.example.com/clip.mp4')).toBeNull();
  });
});

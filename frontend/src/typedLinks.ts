import type {JsonValue} from './types';

export function typedLinks(value:JsonValue|undefined):{type:string;url:string}[] {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return [];
  return Object.entries(value).sort(([a],[b])=>a.localeCompare(b)).flatMap(([type,url]) => {
    if (typeof url !== 'string' || !url || url.trim() !== url || /[\\\x00-\x1f\x7f]/.test(url)) return [];
    if (url.startsWith('/') && !url.startsWith('//')) return [{type,url}];
    try { const u = new URL(url); if (['http:','https:'].includes(u.protocol) && u.hostname && !u.username && !u.password) return [{type,url}]; } catch { /* Doctor reports invalid links; never make them executable. */ }
    return [];
  });
}

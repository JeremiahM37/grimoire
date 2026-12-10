import type {Note} from './types';
import {typedLinks} from './typedLinks';

export function TypedLinkBar({note}:{note:Note}) {
  if (note.locked) return null;
  const links = typedLinks(note.frontmatter.links);
  if (!links.length) return null;
  return <nav className="typed-link-bar" aria-label="Note links">{links.map(link =>
    <a key={link.type} href={link.url} target="_blank" rel="noopener noreferrer"><span>{link.type}</span> ↗</a>
  )}</nav>;
}

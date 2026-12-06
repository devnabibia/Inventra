import React from 'react';
import { createRoot, type Root } from 'react-dom/client';
import InsightsWidget, { type InsightsProps } from './components/InsightsWidget';

export function mountReactInsights(node: HTMLElement, initialProps: InsightsProps) {
  const root: Root = createRoot(node);
  const render = (props: InsightsProps) => root.render(React.createElement(InsightsWidget, props));
  render(initialProps);

  return {
    update(props: InsightsProps) { render(props); },
    destroy() { root.unmount(); },
  };
}

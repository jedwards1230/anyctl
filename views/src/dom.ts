/** @file DOM helpers shared by the renderers. */

import { humanizeKey } from "./format";

/** Create an element. Strings become text nodes, so result data is never HTML. */
export function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  className = "",
  ...children: (Node | string)[]
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  if (className) node.className = className;
  node.append(...children);
  return node;
}

export function button(className: string, label: string, onClick: () => void): HTMLButtonElement {
  const btn = el("button", className, label);
  btn.type = "button";
  btn.addEventListener("click", onClick);
  return btn;
}

/** A readable field label that keeps the original key in its tooltip. */
export function labelled<K extends "dt" | "h2" | "span">(
  tag: K,
  key: string,
  dropUnit = false,
): HTMLElementTagNameMap[K] {
  const node = el(tag, "", humanizeKey(key, dropUnit));
  node.title = key;
  return node;
}

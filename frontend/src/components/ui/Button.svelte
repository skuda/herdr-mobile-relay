<script module lang="ts">
  // The button that got the latest press.
  let pressed: Element | null = null;
  document.addEventListener('pointerdown', ({ target }) => {
    pressed = target instanceof Element ? target.closest('button') : null;
  }, true);
</script>

<script lang="ts">
  import type { HTMLButtonAttributes } from 'svelte/elements';
  import type { Snippet } from 'svelte';

  type Props = HTMLButtonAttributes & {
    variant?: 'default' | 'secondary' | 'danger' | 'ghost' | 'trust';
    size?: 'default' | 'sm' | 'icon';
    children?: Snippet;
    /** Like onclick, but ignores a tap that did not start here: Chromium sends it to the button under the finger at release. */
    onpress?: () => void;
  };

  let { variant = 'default', size = 'default', class: className = '', children, type = 'button', onpress, ...rest }: Props = $props();
  const answer = $derived(onpress && {
    onclick: (event: MouseEvent) => {
      if ((event as PointerEvent).pointerType !== 'touch' || pressed === event.currentTarget) onpress();
    },
  });
</script>

<button {type} class={`button button-${variant} button-${size} ${className}`} {...rest} {...answer}>
  {@render children?.()}
</button>

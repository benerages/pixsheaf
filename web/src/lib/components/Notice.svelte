<script lang="ts">
  import type { Snippet } from "svelte";
  import { t } from "../i18n/i18n.svelte";

  // A notice about a selection that the user can dismiss.
  let { children, ondismiss }: { children: Snippet; ondismiss: () => void } = $props();
</script>

<div
  class="flex items-start gap-3 rounded-xl border border-amber-300 bg-amber-50 p-4 text-sm text-amber-950 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-50"
  role="status"
>
  <div class="min-w-0 flex-1 space-y-2">
    {@render children()}
  </div>
  <button type="button" class="btn-quiet shrink-0" onclick={ondismiss}>
    {t("removed.dismiss")}
  </button>
</div>

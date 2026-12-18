<script lang="ts">
	import { DownloadIcon } from '@lucide/svelte';
	import { PDFViewer } from '@embedpdf/viewer-svelte';
	import { downloadProtectedFile, fetchProtectedFile } from '#lib/data/attachments.ts';
	import ModelViewer from './model-viewer.svelte';
	import type { PreviewSource } from './types.ts';

	type Props = {
		/** What to show; null shows `emptyText`. */
		preview: PreviewSource | null;
		height: string;
		emptyText?: string;
	};

	let { preview, height, emptyText = 'Nothing selected.' }: Props = $props();

	/** Text previews show at most this many characters. */
	const MAX_TEXT = 200_000;

	/**
	 * The protected file to load (`src` of a `protectedFile` preview that is shown inline),
	 * or ''. A primitive, so a new preview object for the same file does not load it again.
	 */
	const protectedSrc = $derived(
		preview?.protectedFile && preview.kind !== 'none' ? preview.src : ''
	);
	/** The loaded protected file as an object URL (revoked when the file changes). */
	let loaded = $state<{ src: string; url: string; error: string } | null>(null);

	$effect(() => {
		const src = protectedSrc;
		if (!src) return;
		const controller = new AbortController();
		let url = '';
		loaded = { src, url: '', error: '' };
		// A fresh file token per load: tokens are short-lived, so none is kept.
		fetchProtectedFile(src, controller.signal)
			.then((blob) => {
				if (controller.signal.aborted) return;
				url = URL.createObjectURL(blob);
				loaded = { src, url, error: '' };
			})
			.catch((error: unknown) => {
				if (controller.signal.aborted) return;
				loaded = {
					src,
					url: '',
					error: error instanceof Error ? error.message : 'Failed to load the file.'
				};
			});
		return () => {
			controller.abort();
			if (url) URL.revokeObjectURL(url);
		};
	});

	/** What the viewers load: the object URL of a protected file, else `preview.src`. */
	const src = $derived(
		!protectedSrc ? (preview?.src ?? '') : loaded?.src === protectedSrc ? loaded.url : ''
	);
	const loadError = $derived(protectedSrc && loaded?.src === protectedSrc ? loaded.error : '');

	let downloadError = $state('');

	async function download() {
		if (!preview?.protectedFile) return;
		downloadError = '';
		try {
			await downloadProtectedFile(preview.src, preview.name);
		} catch (error) {
			downloadError = error instanceof Error ? error.message : 'Failed to download the file.';
		}
	}

	let text = $state<{ src: string; content: string; error: string } | null>(null);

	$effect(() => {
		if (preview?.kind !== 'text' || !src) return;
		const current = src;
		let cancelled = false;
		text = { src: current, content: '', error: '' };
		fetch(current)
			.then((response) => {
				if (!response.ok) throw new Error(`Failed to load the file (${response.status}).`);
				return response.text();
			})
			.then((content) => {
				if (cancelled) return;
				text = {
					src: current,
					content:
						content.length > MAX_TEXT ? `${content.slice(0, MAX_TEXT)}\n\n… (truncated)` : content,
					error: ''
				};
			})
			.catch((error: unknown) => {
				if (cancelled) return;
				text = {
					src: current,
					content: '',
					error: error instanceof Error ? error.message : 'Failed to load the file.'
				};
			});
		return () => {
			cancelled = true;
		};
	});
</script>

{#snippet message(content: string)}
	<div
		class="flex items-center justify-center p-4 text-center text-sm text-muted-foreground"
		style="height: {height};"
	>
		{content}
	</div>
{/snippet}

{#if !preview || !preview.src}
	{@render message(emptyText)}
{:else if loadError}
	{@render message(loadError)}
{:else if !src && preview.kind !== 'none'}
	{@render message('Loading…')}
{:else if preview.kind === 'pdf'}
	<PDFViewer
		{src}
		theme={{ preference: 'system', accent: '#7c3aed' }}
		style="height: {height}; width: 100%;"
	/>
{:else if preview.kind === 'image' || preview.kind === 'svg'}
	<div
		class={[
			'flex items-center justify-center',
			preview.kind === 'svg'
				? // #001023 is the board background of KiCad's default PCB editor theme.
					['p-6', preview.background === 'dark' ? 'bg-[#001023]' : 'bg-white']
				: 'p-2'
		]}
		style="height: {height};"
	>
		<!-- KiCad SVGs have a tiny intrinsic size in mm, so scale them up to fill the pane. -->
		<img
			{src}
			alt={preview.name}
			class={preview.kind === 'svg'
				? 'h-full w-full object-contain'
				: 'max-h-full max-w-full object-contain'}
		/>
	</div>
{:else if preview.kind === '3d'}
	{#key src}
		<ModelViewer {src} name={preview.name} {height} />
	{/key}
{:else if preview.kind === 'text'}
	{#if text?.src !== src || (!text.content && !text.error)}
		{@render message('Loading…')}
	{:else if text.error}
		{@render message(text.error)}
	{:else}
		<pre
			class="overflow-auto p-3 font-mono text-xs whitespace-pre-wrap"
			style="height: {height};">{text.content}</pre>
	{/if}
{:else}
	<div
		class="flex flex-col items-center justify-center gap-2 p-4 text-center text-sm text-muted-foreground"
		style="height: {height};"
	>
		<span>No preview for this file type.</span>
		{#if preview.protectedFile}
			<!-- A button, not a link: the bare URL of a protected file is refused, so it gets a
			     file token when clicked (middle-click or "copy link" would get a 404). -->
			<button
				type="button"
				onclick={download}
				class="inline-flex cursor-pointer items-center gap-1 font-medium text-foreground underline underline-offset-4"
			>
				<DownloadIcon class="size-4" />
				Download {preview.name}
			</button>
		{:else}
			<a
				href={preview.src}
				download={preview.name}
				target="_blank"
				rel="noopener"
				class="inline-flex items-center gap-1 font-medium text-foreground underline underline-offset-4"
			>
				<DownloadIcon class="size-4" />
				Download {preview.name}
			</a>
		{/if}
		{#if downloadError}<span class="text-destructive">{downloadError}</span>{/if}
	</div>
{/if}

<script lang="ts">
	import { CheckCheckIcon, CheckIcon, ExternalLinkIcon } from '@lucide/svelte';
	import { Badge, type BadgeVariant } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Select from '#lib/components/ui/select/index.js';
	import { auth } from '#lib/data/auth.svelte.ts';
	import {
		SEVERITY_LABELS,
		SOURCE_LABELS,
		defaultFilter,
		filterNotices,
		isResolved,
		isUnread,
		sortNotices,
		type NoticeFilter
	} from '#lib/data/notifications.ts';
	import { notifications } from '#lib/data/notifications.svelte.ts';

	notifications.start();

	let filter = $state<NoticeFilter>({ ...defaultFilter });

	const userId = $derived(auth.record?.id ?? '');
	const shown = $derived(sortNotices(filterNotices(notifications.notices, filter)));
	const hasUnread = $derived(notifications.unread > 0);

	const stateOptions = [
		{ value: 'active', label: 'Active' },
		{ value: 'resolved', label: 'Resolved' },
		{ value: 'all', label: 'All' }
	];
	const severityOptions = [
		{ value: 'all', label: 'All severities' },
		...Object.entries(SEVERITY_LABELS).map(([value, label]) => ({ value, label }))
	];
	const sourceOptions = [
		{ value: 'all', label: 'All sources' },
		...Object.entries(SOURCE_LABELS).map(([value, label]) => ({ value, label }))
	];

	const severityVariant: Record<string, BadgeVariant> = {
		error: 'destructive',
		warning: 'default',
		info: 'secondary'
	};

	/** PocketBase dates look like "2026-01-02 03:04:05.000Z". */
	function formatDate(value: string | undefined): string {
		if (!value) return '';
		const date = new Date(value.replace(' ', 'T'));
		return Number.isNaN(date.getTime()) ? value : date.toLocaleString();
	}
</script>

<div class="flex flex-wrap items-center gap-2">
	<h2 class="me-2 text-base font-semibold">Notifications</h2>
	<Select.Root type="single" items={stateOptions} bind:value={filter.state}>
		<Select.Trigger class="w-32" aria-label="State"><Select.Value /></Select.Trigger>
		<Select.Content>
			{#each stateOptions as option (option.value)}
				<Select.Item value={option.value} label={option.label}>{option.label}</Select.Item>
			{/each}
		</Select.Content>
	</Select.Root>
	<Select.Root type="single" items={severityOptions} bind:value={filter.severity}>
		<Select.Trigger class="w-40" aria-label="Severity"><Select.Value /></Select.Trigger>
		<Select.Content>
			{#each severityOptions as option (option.value)}
				<Select.Item value={option.value} label={option.label}>{option.label}</Select.Item>
			{/each}
		</Select.Content>
	</Select.Root>
	<Select.Root type="single" items={sourceOptions} bind:value={filter.source}>
		<Select.Trigger class="w-40" aria-label="Source"><Select.Value /></Select.Trigger>
		<Select.Content>
			{#each sourceOptions as option (option.value)}
				<Select.Item value={option.value} label={option.label}>{option.label}</Select.Item>
			{/each}
		</Select.Content>
	</Select.Root>
	<Button
		class="ms-auto"
		variant="outline"
		size="sm"
		disabled={!hasUnread}
		onclick={() => notifications.markAllRead()}><CheckCheckIcon />Read all</Button
	>
</div>

{#if !notifications.loaded}
	<p class="text-sm text-muted-foreground">Loading…</p>
{:else if shown.length === 0}
	<p class="text-sm text-muted-foreground">No notifications.</p>
{:else}
	<ul class="flex flex-col gap-2">
		{#each shown as notice (notice.id)}
			{@const unread = isUnread(notice, userId)}
			<li class="flex flex-col gap-2 rounded-lg border p-3" class:bg-muted={!unread}>
				<div class="flex flex-wrap items-center gap-2">
					{#if unread && !isResolved(notice)}
						<span class="size-2 shrink-0 rounded-full bg-primary" title="Unread"></span>
					{/if}
					<Badge variant={severityVariant[notice.severity]}
						>{SEVERITY_LABELS[notice.severity]}</Badge
					>
					<Badge variant="outline">{SOURCE_LABELS[notice.source]}</Badge>
					{#if isResolved(notice)}<Badge variant="secondary">Resolved</Badge>{/if}
					<span class="font-medium">{notice.title || notice.key}</span>
					<span class="ms-auto flex gap-1">
						{#if notice.link}
							<Button size="sm" variant="ghost" href={notice.link}><ExternalLinkIcon />Open</Button>
						{/if}
						{#if unread}
							<Button size="sm" variant="ghost" onclick={() => notifications.markRead(notice.id)}
								><CheckIcon />Mark read</Button
							>
						{/if}
					</span>
				</div>
				{#if notice.body}
					<p class="text-sm break-words whitespace-pre-wrap text-muted-foreground">{notice.body}</p>
				{/if}
				<p class="text-xs text-muted-foreground">
					Last seen {formatDate(notice.lastSeen)}
					{#if (notice.count ?? 0) > 1}· raised {notice.count} times since {formatDate(
							notice.firstSeen
						)}{/if}
					{#if notice.resolved}· resolved {formatDate(notice.resolved)}{/if}
				</p>
			</li>
		{/each}
	</ul>
{/if}

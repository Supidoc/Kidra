<script lang="ts">
	import { CopyIcon, Trash2Icon } from '@lucide/svelte';
	import ConfirmDeleteDialog from '#lib/components/confirm-delete-dialog.svelte';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import * as Dialog from '#lib/components/ui/dialog/index.js';
	import * as Field from '#lib/components/ui/field/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { errorMessage } from '#lib/data/errors.ts';
	import type { AttachmentsRecord } from '#lib/data/pocketbase-types.ts';
	import {
		PRIVATE_MODEL_EXTENSIONS,
		PRIVATE_MODEL_VARIABLE,
		deletePrivateModel,
		listPrivateModels,
		privateModelExtension,
		privateModelPath,
		uploadPrivateModel
	} from '#lib/data/private-models.ts';
	import { notify } from '#lib/notify.ts';

	type Props = { open?: boolean };
	let { open = $bindable(false) }: Props = $props();

	const id = $props.id();
	let models = $state<AttachmentsRecord[]>([]);
	let loading = $state(false);
	let uploading = $state(false);
	let notRedistributable = $state(true);
	let toDelete = $state<AttachmentsRecord>();
	let deleteOpen = $state(false);

	async function load() {
		loading = true;
		try {
			models = await listPrivateModels();
		} catch (error) {
			notify.error(errorMessage(error), 'Could not load the models');
		} finally {
			loading = false;
		}
	}

	$effect(() => {
		if (open) load();
	});

	async function upload(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
		event.preventDefault();
		const form = new FormData(event.currentTarget);
		const file = form.get('file');
		if (!(file instanceof File) || !file.size) return;
		uploading = true;
		try {
			await uploadPrivateModel(file, String(form.get('name') ?? ''), notRedistributable);
			event.currentTarget.reset();
			await load();
		} catch (error) {
			notify.error(errorMessage(error), 'Upload failed');
		} finally {
			uploading = false;
		}
	}

	async function copyPath(model: AttachmentsRecord) {
		try {
			await navigator.clipboard.writeText(privateModelPath(model));
			notify.success('Paste it into the 3D model path in KiCad’s footprint editor.', 'Path copied');
		} catch {
			notify.error('Could not copy the path to the clipboard.');
		}
	}

	async function remove(model: AttachmentsRecord) {
		try {
			await deletePrivateModel(model.id);
			await load();
		} catch (error) {
			notify.error(errorMessage(error), 'Delete failed');
		}
	}
</script>

<Dialog.Root bind:open>
	<Dialog.Content class="sm:max-w-xl">
		<Dialog.Header>
			<Dialog.Title>Private 3D models</Dialog.Title>
			<Dialog.Description>
				Licensed models that cannot go into the library repository. Copy a model's path into KiCad's
				footprint editor and set the path variable <code>{PRIVATE_MODEL_VARIABLE}</code> to the
				folder that <code>kidra models sync</code> fills.
			</Dialog.Description>
		</Dialog.Header>

		<ul class="grid max-h-64 gap-2 overflow-y-auto">
			{#each models as model (model.id)}
				<li class="flex items-center gap-2 text-sm">
					<span class="min-w-0 flex-1 truncate" title={model.contentHash}>
						{model.name || model.file}
					</span>
					<Badge variant="outline">{privateModelExtension(model.file) || 'other'}</Badge>
					{#if model.redistributable}
						<Badge variant="secondary">redistributable</Badge>
					{/if}
					<Button
						size="icon-sm"
						variant="ghost"
						aria-label="Copy path of {model.name || model.file}"
						title="Copy path"
						disabled={!privateModelPath(model)}
						onclick={() => copyPath(model)}><CopyIcon /></Button
					>
					<Button
						size="icon-sm"
						variant="ghost"
						aria-label="Delete {model.name || model.file}"
						title="Delete"
						onclick={() => {
							toDelete = model;
							deleteOpen = true;
						}}><Trash2Icon /></Button
					>
				</li>
			{:else}
				<li class="text-sm text-muted-foreground">
					{loading ? 'Loading…' : 'No models stored yet.'}
				</li>
			{/each}
		</ul>

		<form onsubmit={upload} class="grid gap-4 border-t pt-4">
			<Field.Group>
				<Field.Field>
					<Field.Label for="{id}-file"
						>Model file ({PRIVATE_MODEL_EXTENSIONS.join(', ')})</Field.Label
					>
					<Input
						id="{id}-file"
						name="file"
						type="file"
						accept={PRIVATE_MODEL_EXTENSIONS.map((extension) => `.${extension}`).join(',')}
						required
					/>
				</Field.Field>
				<Field.Field>
					<Field.Label for="{id}-name">Name</Field.Label>
					<Input id="{id}-name" name="name" placeholder="Defaults to the file name" />
				</Field.Field>
				<Field.Field orientation="horizontal">
					<Checkbox id="{id}-private" bind:checked={notRedistributable} />
					<Field.Label for="{id}-private">Not redistributable (licensed)</Field.Label>
				</Field.Field>
			</Field.Group>
			<Dialog.Footer>
				<Button type="submit" disabled={uploading}>{uploading ? 'Uploading…' : 'Upload'}</Button>
			</Dialog.Footer>
		</form>
	</Dialog.Content>
</Dialog.Root>

<ConfirmDeleteDialog
	bind:open={deleteOpen}
	itemName={toDelete?.name || toDelete?.file || ''}
	entityLabel="model"
	onConfirm={() => toDelete && remove(toDelete)}
/>

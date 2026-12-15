import { pb } from './client.ts';
import type { AttachmentsRecord } from './pocketbase-types.ts';

/*
 * Private 3D models: licensed models that cannot go into the library repository. They are
 * stored as attachments of kind 3d-model; the server fills `contentHash` (sha256) on upload.
 * A footprint refers to one as `${KIDRA_PRIVATE_3DMODELS}/<hash>.<ext>`: the 3D preview reads
 * it from storage and `kidra models sync` copies the file to the member's folder.
 */

/** The KiCad path variable of the folder `kidra models sync` fills. */
export const PRIVATE_MODEL_VARIABLE = 'KIDRA_PRIVATE_3DMODELS';

/** Model formats that can be stored as private models. */
export const PRIVATE_MODEL_EXTENSIONS = ['step', 'stp', 'wrl'];

/** The lower-case extension of the stored file when it is an allowed model format, else ''. */
export function privateModelExtension(fileName: string | undefined): string {
	const dot = (fileName ?? '').lastIndexOf('.');
	const extension = dot > 0 ? (fileName ?? '').slice(dot + 1).toLowerCase() : '';
	return PRIVATE_MODEL_EXTENSIONS.includes(extension) ? extension : '';
}

/**
 * The model path to paste into KiCad's footprint editor, `${KIDRA_PRIVATE_3DMODELS}/<hash>.<ext>`,
 * or '' when the record has no hash or no allowed model file.
 */
export function privateModelPath(record: Pick<AttachmentsRecord, 'contentHash' | 'file'>): string {
	const extension = privateModelExtension(record.file);
	if (!record.contentHash || !extension) return '';
	return `\${${PRIVATE_MODEL_VARIABLE}}/${record.contentHash}.${extension}`;
}

/** The models stored on the instance, newest first. */
export function listPrivateModels(): Promise<AttachmentsRecord[]> {
	return pb.collection('attachments').getFullList<AttachmentsRecord>({
		filter: 'kind = "3d-model" && contentHash != ""',
		sort: '-created'
	});
}

/**
 * Uploads a model file. `notRedistributable` (the default for private models) keeps it out
 * of anything that is shared; the model is then only served to members of this instance.
 *
 * @returns a rejected promise for a file that is not STEP or WRL, or with the server's error.
 */
export function uploadPrivateModel(
	file: File,
	name: string,
	notRedistributable: boolean
): Promise<AttachmentsRecord> {
	if (!privateModelExtension(file.name)) {
		return Promise.reject(
			new Error(`Only ${PRIVATE_MODEL_EXTENSIONS.join(', ')} files can be stored.`)
		);
	}
	const body = new FormData();
	body.append('name', name.trim() || file.name);
	body.append('kind', '3d-model');
	body.append('redistributable', String(!notRedistributable));
	body.append('file', file);
	return pb.collection('attachments').create<AttachmentsRecord>(body);
}

export async function deletePrivateModel(id: string): Promise<void> {
	await pb.collection('attachments').delete(id);
}

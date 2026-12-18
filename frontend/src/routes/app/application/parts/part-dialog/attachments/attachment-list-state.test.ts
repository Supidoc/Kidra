import { describe, expect, it, vi } from 'vitest';

vi.mock('#lib/data/client.ts', () => ({
	apiUrl: (path: string) => path,
	pb: {
		files: {
			getURL: (record: { id: string; collectionName: string }, file: string) =>
				`/api/files/${record.collectionName}/${record.id}/${file}`
		}
	}
}));

const { attachmentPreview } = await import('./attachment-list-state.svelte.ts');

describe('attachmentPreview', () => {
	it('marks a stored attachment file as protected', () => {
		const record = { id: 'a1', file: 'ds_x.pdf' } as Parameters<typeof attachmentPreview>[1];
		expect(attachmentPreview({ id: 'a1' }, record, '')).toEqual({
			kind: 'pdf',
			src: '/api/files/attachments/a1/ds_x.pdf',
			name: 'ds_x.pdf',
			protectedFile: true
		});
	});

	it('leaves links and local files unprotected', () => {
		expect(
			attachmentPreview({ id: 'x', url: 'https://example.com/ds.pdf' }, undefined, '')
		).toEqual({ kind: 'pdf', src: 'https://example.com/ds.pdf', name: 'ds.pdf' });
		const file = new File(['x'], 'm.step');
		expect(attachmentPreview({ id: 'new-1', file }, undefined, 'blob:local')).toEqual({
			kind: '3d',
			src: 'blob:local',
			name: 'm.step'
		});
	});
});

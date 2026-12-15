import { describe, expect, it, vi } from 'vitest';
import type { FileNameString } from './pocketbase-types.ts';

const fileName = (name: string) => name as FileNameString;

vi.mock('./client.ts', () => ({ pb: {} }));

const { privateModelExtension, privateModelPath, uploadPrivateModel } =
	await import('./private-models.ts');

const hash = 'ab'.repeat(32);

describe('privateModelExtension', () => {
	it('accepts step, stp and wrl in any case', () => {
		expect(privateModelExtension('Part_x1.STEP')).toBe('step');
		expect(privateModelExtension('a.stp')).toBe('stp');
		expect(privateModelExtension('a.b.wrl')).toBe('wrl');
	});

	it('rejects other formats and missing names', () => {
		expect(privateModelExtension('a.stl')).toBe('');
		expect(privateModelExtension('step')).toBe('');
		expect(privateModelExtension(undefined)).toBe('');
	});
});

describe('privateModelPath', () => {
	it('builds the KiCad path from hash and file extension', () => {
		expect(privateModelPath({ contentHash: hash, file: fileName('Part_x1.STEP') })).toBe(
			`\${KIDRA_PRIVATE_3DMODELS}/${hash}.step`
		);
	});

	it('is empty without hash or an allowed model file', () => {
		expect(privateModelPath({ contentHash: '', file: fileName('a.step') })).toBe('');
		expect(privateModelPath({ contentHash: hash, file: fileName('a.png') })).toBe('');
		expect(privateModelPath({ contentHash: hash })).toBe('');
	});
});

describe('uploadPrivateModel', () => {
	it('rejects files that are not STEP or WRL', async () => {
		await expect(uploadPrivateModel(new File(['x'], 'a.stl'), '', true)).rejects.toThrow(/step/);
	});
});

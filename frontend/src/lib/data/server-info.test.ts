import { describe, expect, it } from 'vitest';
import {
	SOURCE_URL,
	environmentBadge,
	loadServerInfo,
	shortCommit,
	sourceUrl,
	versionLabel,
	type ServerInfo
} from './server-info.ts';

const info = (extra: Partial<ServerInfo> = {}): ServerInfo => ({
	version: '0.2.0+b33b56e',
	commit: 'b33b56e0123456789abcdef0123456789abcdef0',
	environment: 'dev',
	kicadCli: true,
	kicadVersion: '10.0.8',
	...extra
});

describe('versionLabel', () => {
	it('uses the server version, including the commit of dev and test builds', () => {
		expect(versionLabel(info(), '0.2.0')).toBe('v0.2.0+b33b56e');
		expect(versionLabel(info({ version: '0.3.0' }), '0.2.0')).toBe('v0.3.0');
		expect(versionLabel(info({ version: 'v0.3.0' }), '0.2.0')).toBe('v0.3.0');
	});
	it('falls back to the build version', () => {
		expect(versionLabel(null, '0.2.0')).toBe('v0.2.0');
		expect(versionLabel(info({ version: '' }), '0.2.0')).toBe('v0.2.0');
	});
	it('marks a local server', () => {
		expect(versionLabel(info({ version: 'dev' }), '0.2.0')).toBe('v0.2.0-local');
	});
});

describe('environmentBadge', () => {
	it('shows every environment except prod', () => {
		expect(environmentBadge(info())).toBe('DEV');
		expect(environmentBadge(info({ environment: 'Test ' }))).toBe('TEST');
		expect(environmentBadge(info({ environment: 'prod' }))).toBeNull();
		expect(environmentBadge(info({ environment: '' }))).toBeNull();
		expect(environmentBadge(null)).toBeNull();
	});
});

describe('commit and source link', () => {
	it('links to the running commit', () => {
		expect(shortCommit(info())).toBe('b33b56e');
		expect(sourceUrl(info())).toBe(`${SOURCE_URL}/tree/b33b56e0123456789abcdef0123456789abcdef0`);
	});
	it('falls back to the repository without a commit', () => {
		expect(shortCommit(info({ commit: 'unknown' }))).toBeNull();
		expect(sourceUrl(info({ commit: 'unknown' }))).toBe(SOURCE_URL);
		expect(sourceUrl(null)).toBe(SOURCE_URL);
	});
});

describe('loadServerInfo', () => {
	it('returns the info, or null when the server fails', async () => {
		const ok = (async () => new Response(JSON.stringify(info()))) as typeof fetch;
		expect(await loadServerInfo(ok)).toEqual(info());
		const failing = (async () => new Response('', { status: 500 })) as typeof fetch;
		expect(await loadServerInfo(failing)).toBeNull();
		const offline = (async () => {
			throw new TypeError('offline');
		}) as typeof fetch;
		expect(await loadServerInfo(offline)).toBeNull();
	});
});

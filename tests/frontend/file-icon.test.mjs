import assert from 'node:assert/strict';
import test from 'node:test';

import { fileIconName } from '../../resources/js/components/fileIcon.ts';

const categories = [
    ['REPORT.PDF', 'pdf'],
    ['notes.DocX', 'word'],
    ['budget.xlsx', 'excel'],
    ['slides.PPTX', 'powerpoint'],
    ['photo.JPEG', 'image'],
    ['clip.mp4', 'video'],
    ['track.mp3', 'audio'],
    ['bundle.tar.gz', 'archive'],
    ['component.TSX', 'code'],
];

for (const [name, icon] of categories) {
    test(`maps ${name} to the ${icon} category`, () => {
        assert.equal(fileIconName(name, 'file'), icon);
    });
}

for (const name of ['README', '.gitignore', 'credentials.unknown']) {
    test(`falls back for ${name}`, () => {
        assert.equal(fileIconName(name, 'file'), 'file');
    });
}

test('keeps folders even when their name looks like a file', () => {
    assert.equal(fileIconName('slides.pptx', 'folder'), 'folder');
    assert.equal(fileIconName('REPORT.PDF', 'folder'), 'folder');
});

import React from 'react';
import {Composition, registerRoot} from 'remotion';
import {Intro} from './intro';
import timing from './timing.json';
import '@fontsource-variable/noto-sans-sc';
import '@fontsource-variable/manrope';
import './style.css';

const Root: React.FC = () => <Composition
  id="AgentermIntro"
  component={Intro}
  width={1920}
  height={1080}
  fps={timing.fps}
  durationInFrames={timing.scenes.at(-1)!}
/>;

registerRoot(Root);

//! Scenes: the objects an app shows. The host is the source of truth; this is a cache
//! fed by atomic snapshots (`begin`, `obj`…, `commit`) and numbered deltas (`set`, `del`, `screen`).

use serde_json::{Map, Value};

pub const MAX_OBJECTS: usize = 64;

#[derive(Debug, Clone, Default, PartialEq)]
pub struct Obj {
    pub id: String,
    pub kind: String,
    pub parent: String,
    pub props: Map<String, Value>,
}

impl Obj {
    fn from(body: &Value) -> Option<Obj> {
        let mut props = body.as_object()?.clone();
        let mut take = |k: &str| match props.remove(k) {
            Some(Value::String(s)) => s,
            _ => String::new(),
        };
        let (id, kind, parent) = (take("id"), take("type"), take("parent"));
        (!id.is_empty() && !kind.is_empty()).then_some(Obj { id, kind, parent, props })
    }

    pub fn str(&self, k: &str) -> &str {
        self.props.get(k).and_then(Value::as_str).unwrap_or("")
    }

    pub fn int(&self, k: &str, default: i64) -> i64 {
        self.props.get(k).and_then(Value::as_i64).unwrap_or(default)
    }

    pub fn flag(&self, k: &str) -> bool {
        self.props.get(k).and_then(Value::as_bool).unwrap_or(false)
    }

    pub fn list(&self, k: &str) -> &[Value] {
        self.props.get(k).and_then(Value::as_array).map_or(&[], Vec::as_slice)
    }
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct Scene {
    pub rev: u64,
    /// the screen on view
    pub screen: String,
    /// the app's initial screen
    pub home: String,
    pub objs: Vec<Obj>,
}

impl Scene {
    pub fn get(&self, id: &str) -> Option<&Obj> {
        self.objs.iter().find(|o| o.id == id)
    }

    pub fn children<'a>(&'a self, parent: &'a str) -> impl Iterator<Item = &'a Obj> {
        self.objs.iter().filter(move |o| o.parent == parent)
    }

    fn header(body: &Value) -> Scene {
        let s = |k: &str| body[k].as_str().unwrap_or("").to_string();
        Scene { rev: body["rev"].as_u64().unwrap_or(0), screen: s("screen"), home: s("home"), objs: Vec::new() }
    }

    fn put(&mut self, o: Obj) {
        if let Some(old) = self.objs.iter_mut().find(|x| x.id == o.id) {
            *old = o;
        } else if self.objs.len() < MAX_OBJECTS {
            self.objs.push(o);
        }
    }

    /// Removes an object and everything under it.
    fn remove(&mut self, id: &str) {
        self.objs.retain(|o| o.id != id);
        while let Some(i) =
            self.objs.iter().position(|o| !o.parent.is_empty() && !self.objs.iter().any(|p| p.id == o.parent))
        {
            self.objs.remove(i);
        }
    }
}

/// What a message did to a channel.
#[derive(Debug, PartialEq, Eq, Clone, Copy)]
pub enum Applied {
    Nothing,
    /// the scene on view changed
    Changed,
    /// lines are missing: a snapshot is needed
    Gap,
}

/// One app's channel: its scene, the snapshot being received and the sequence.
#[derive(Default)]
pub struct Channel {
    pub scene: Option<Scene>,
    staging: Option<Scene>,
    expect: Option<u32>,
    /// deltas are ignored until the next snapshot
    pub awaiting: bool,
    pub asked_ms: Option<u32>,
}

impl Channel {
    /// After a new handshake: sequences start over; the old scene stays on view until replaced.
    pub fn relink(&mut self) {
        self.expect = None;
        self.staging = None;
        self.awaiting = true;
        self.asked_ms = None;
    }

    /// The host's next sequence number, from its keepalive: catches lines lost at the tail.
    pub fn check_tail(&mut self, next: u32) -> Applied {
        if !self.awaiting && self.expect != Some(next) {
            self.gap();
            return Applied::Gap;
        }
        Applied::Nothing
    }

    fn gap(&mut self) {
        self.awaiting = true;
        self.staging = None;
        self.asked_ms = None;
    }

    pub fn apply(&mut self, seq: u32, verb: &str, body: &Value) -> Applied {
        if verb == "begin" {
            self.expect = Some(seq.wrapping_add(1));
            self.staging = Some(Scene::header(body));
            self.awaiting = false;
            return Applied::Nothing;
        }
        if self.awaiting {
            return Applied::Nothing;
        }
        if self.expect != Some(seq) {
            self.gap();
            return Applied::Gap;
        }
        self.expect = Some(seq.wrapping_add(1));
        if let Some(st) = &mut self.staging {
            match verb {
                "obj" => {
                    if let Some(o) = Obj::from(body) {
                        st.put(o);
                    }
                }
                "commit" => {
                    self.scene = self.staging.take();
                    return Applied::Changed;
                }
                _ => {}
            }
            return Applied::Nothing;
        }
        let Some(sc) = &mut self.scene else { return Applied::Nothing };
        if let Some(r) = body["rev"].as_u64() {
            sc.rev = r;
        }
        match verb {
            "set" => {
                let Some(o) = sc.objs.iter_mut().find(|o| Some(o.id.as_str()) == body["id"].as_str()) else {
                    return Applied::Nothing;
                };
                for (k, v) in body["props"].as_object().into_iter().flatten() {
                    if v.is_null() {
                        o.props.remove(k);
                    } else {
                        o.props.insert(k.clone(), v.clone());
                    }
                }
            }
            "add" => {
                if let Some(o) = Obj::from(&body["obj"]) {
                    sc.put(o);
                }
            }
            "del" => {
                for id in body["ids"].as_array().into_iter().flatten().filter_map(Value::as_str) {
                    sc.remove(id);
                }
            }
            "screen" => sc.screen = body["id"].as_str().unwrap_or("").to_string(),
            _ => return Applied::Nothing,
        }
        Applied::Changed
    }
}
